package httpapp

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mux-agent/internal/command"
	"mux-agent/internal/mux"
)

type handlerRunnerCall struct {
	args    []string
	options command.Options
}

type handlerRunnerOutcome struct {
	result command.Result
	err    error
}

type handlerRunner struct {
	t        *testing.T
	mu       sync.Mutex
	calls    []handlerRunnerCall
	outcomes []handlerRunnerOutcome
}

func (r *handlerRunner) Run(_ context.Context, name string, args []string, options command.Options) (command.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if name != "tmux" {
		r.t.Errorf("command = %q, want tmux", name)
	}
	clonedOptions := options
	clonedOptions.Input = append([]byte(nil), options.Input...)
	r.calls = append(r.calls, handlerRunnerCall{args: append([]string(nil), args...), options: clonedOptions})
	if len(r.outcomes) == 0 {
		r.t.Errorf("unexpected tmux call: %q", args)
		return command.Result{}, errors.New("unexpected tmux call")
	}
	outcome := r.outcomes[0]
	r.outcomes = r.outcomes[1:]
	return outcome.result, outcome.err
}

func (r *handlerRunner) Calls() []handlerRunnerCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]handlerRunnerCall(nil), r.calls...)
}

func handlerSuccess(stdout string) handlerRunnerOutcome {
	return handlerRunnerOutcome{result: command.Result{Stdout: stdout}}
}

func newHandlerService(t *testing.T, runner command.Runner) *mux.Service {
	t.Helper()
	service, err := mux.NewService(mux.Options{
		AllowedRoots:     []string{t.TempDir()},
		Runner:           runner,
		PromptLimitBytes: 64 * 1024,
		HistoryLimit:     10_000,
		SessionCacheTTL:  time.Minute,
	})
	if err != nil {
		t.Fatalf("mux.NewService() error = %v", err)
	}
	return service
}

func performRequest(handler http.Handler, method, target, host, origin, contentType string, body io.Reader) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, body)
	if host != "" {
		request.Host = host
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func responseErrorCode(t *testing.T, response *httptest.ResponseRecorder) string {
	t.Helper()
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response JSON = %q: %v", response.Body.String(), err)
	}
	return payload.Error.Code
}

func TestHealthResponseAndDefaultCORS(t *testing.T) {
	handler := New(Options{BodyLimitBytes: 1024})
	response := performRequest(handler, http.MethodGet, "http://localhost/api/health", "localhost:8787", "http://localhost:3001", "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if response.Body.String() != `{"ok":true}` {
		t.Errorf("body = %q, want health JSON", response.Body.String())
	}
	if got := response.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := response.Header().Get("Content-Length"); got != strconv.Itoa(response.Body.Len()) {
		t.Errorf("Content-Length = %q, want %d", got, response.Body.Len())
	}
	if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:3001" {
		t.Errorf("Access-Control-Allow-Origin = %q", got)
	}
	if got := response.Header().Values("Vary"); !reflect.DeepEqual(got, []string{"Origin"}) {
		t.Errorf("Vary = %q", got)
	}
}

func TestCORSAllowsConfiguredPreflightAndRejectsOtherOrigins(t *testing.T) {
	const allowedOrigin = "https://localhost:4443"
	handler := New(Options{
		AllowedOrigins:  []string{allowedOrigin},
		OriginsExplicit: true,
		BodyLimitBytes:  1024,
	})
	preflight := performRequest(handler, http.MethodOptions, "http://localhost/api/tmux/sessions", "127.0.0.1:8787", allowedOrigin, "", nil)
	if preflight.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, body = %s", preflight.Code, preflight.Body.String())
	}
	if preflight.Header().Get("Access-Control-Allow-Origin") != allowedOrigin {
		t.Errorf("preflight Allow-Origin = %q", preflight.Header().Get("Access-Control-Allow-Origin"))
	}
	if preflight.Header().Get("Access-Control-Allow-Methods") != "GET, POST, DELETE, OPTIONS" {
		t.Errorf("preflight Allow-Methods = %q", preflight.Header().Get("Access-Control-Allow-Methods"))
	}
	if preflight.Header().Get("Access-Control-Allow-Headers") != "Content-Type" || preflight.Header().Get("Access-Control-Max-Age") != "600" {
		t.Errorf("preflight headers = %#v", preflight.Header())
	}

	rejected := performRequest(handler, http.MethodGet, "http://localhost/api/health", "localhost", "http://evil.example", "", nil)
	if rejected.Code != http.StatusForbidden || responseErrorCode(t, rejected) != "ORIGIN_FORBIDDEN" {
		t.Errorf("rejected origin response = %d %s", rejected.Code, rejected.Body.String())
	}
	if rejected.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("rejected origin was echoed: %q", rejected.Header().Get("Access-Control-Allow-Origin"))
	}

	defaultHandler := New(Options{BodyLimitBytes: 1024})
	httpsLoopback := performRequest(defaultHandler, http.MethodGet, "http://localhost/api/health", "localhost", "https://localhost:3001", "", nil)
	if httpsLoopback.Code != http.StatusForbidden || responseErrorCode(t, httpsLoopback) != "ORIGIN_FORBIDDEN" {
		t.Errorf("default HTTPS origin response = %d %s", httpsLoopback.Code, httpsLoopback.Body.String())
	}
}

func TestHostHeaderAllowsLoopbackAndConfiguredHosts(t *testing.T) {
	handler := New(Options{BodyLimitBytes: 1024, AllowedHosts: []string{"100.126.87.86", "agent.example"}})
	accepted := []string{
		"localhost", "LOCALHOST:8787", "127.0.0.1", "127.0.0.1:1", "[::1]", "[::1]:65535",
		"100.126.87.86", "100.126.87.86:8787", "AGENT.EXAMPLE:8787",
	}
	for _, host := range accepted {
		t.Run("accept "+host, func(t *testing.T) {
			response := performRequest(handler, http.MethodGet, "http://localhost/api/health", host, "", "", nil)
			if response.Code != http.StatusOK {
				t.Errorf("host %q status = %d, body = %s", host, response.Code, response.Body.String())
			}
		})
	}
	rejected := []string{"", "evil.example", "localhost.evil.example", "localhost:bad", "localhost/path", "localhost@evil.example", "127.0.0.2"}
	for _, host := range rejected {
		t.Run("reject "+host, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "http://localhost/api/health", nil)
			request.Host = host
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusForbidden || responseErrorCode(t, response) != "HOST_FORBIDDEN" {
				t.Errorf("host %q response = %d %s", host, response.Code, response.Body.String())
			}
		})
	}
}

func TestConfiguredHostAllowsSameOriginRequests(t *testing.T) {
	handler := New(Options{BodyLimitBytes: 1024, AllowedHosts: []string{"100.126.87.86"}})
	origin := "http://100.126.87.86:8787"
	accepted := performRequest(handler, http.MethodGet, origin+"/api/health", "100.126.87.86:8787", origin, "", nil)
	if accepted.Code != http.StatusOK {
		t.Fatalf("same-origin status = %d, body = %s", accepted.Code, accepted.Body.String())
	}
	if accepted.Header().Get("Access-Control-Allow-Origin") != origin {
		t.Errorf("same-origin Allow-Origin = %q", accepted.Header().Get("Access-Control-Allow-Origin"))
	}

	rejected := performRequest(handler, http.MethodGet, origin+"/api/health", "100.126.87.86:8787", "http://100.126.87.86:3000", "", nil)
	if rejected.Code != http.StatusForbidden || responseErrorCode(t, rejected) != "ORIGIN_FORBIDDEN" {
		t.Errorf("cross-port origin response = %d %s", rejected.Code, rejected.Body.String())
	}
}

func TestMutationRequiresOneBoundedJSONValue(t *testing.T) {
	service := newHandlerService(t, &handlerRunner{t: t})
	handler := New(Options{Service: service, BodyLimitBytes: 32})
	tests := []struct {
		name          string
		contentType   string
		body          string
		contentLength int64
		status        int
		code          string
	}{
		{name: "missing content type", body: `{}`, status: 415, code: "UNSUPPORTED_MEDIA_TYPE"},
		{name: "wrong content type", contentType: "text/plain", body: `{}`, status: 415, code: "UNSUPPORTED_MEDIA_TYPE"},
		{name: "malformed", contentType: "application/json; charset=utf-8", body: `{`, status: 400, code: "INVALID_JSON"},
		{name: "empty", contentType: "application/json", body: ``, status: 400, code: "INVALID_JSON"},
		{name: "trailing value", contentType: "application/json", body: `{} {}`, status: 400, code: "INVALID_JSON"},
		{name: "known oversized", contentType: "application/json", body: strings.Repeat(" ", 33), status: 413, code: "BODY_TOO_LARGE"},
		{name: "streamed oversized", contentType: "application/json", body: strings.Repeat(" ", 33), contentLength: -1, status: 413, code: "BODY_TOO_LARGE"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "http://localhost/api/tmux/sessions", strings.NewReader(test.body))
			request.Host = "localhost"
			if test.contentType != "" {
				request.Header.Set("Content-Type", test.contentType)
			}
			if test.contentLength == -1 {
				request.ContentLength = -1
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status || responseErrorCode(t, response) != test.code {
				t.Errorf("response = %d %s, want %d %s", response.Code, response.Body.String(), test.status, test.code)
			}
		})
	}
}

func TestCreateSessionForwardsCodexLaunchOptions(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	missing := &command.Error{Command: "tmux", ExitCode: 1, Stderr: "no server running"}
	runner := &handlerRunner{t: t, outcomes: []handlerRunnerOutcome{
		{err: missing},
		handlerSuccess("%41\n"),
		handlerSuccess(""),
		handlerSuccess("%42\n"),
		handlerSuccess(""),
	}}
	service, err := mux.NewService(mux.Options{
		AllowedRoots: []string{root}, Runner: runner, PromptLimitBytes: 64 * 1024,
		HistoryLimit: 10_000, SessionCacheTTL: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := New(Options{Service: service, BodyLimitBytes: 2048})
	body := strings.NewReader(`{"directory":` + strconv.Quote(root) + `,"mode":"new","model":"gpt-5.6-terra","reasoningEffort":"high","yolo":true,"fast":true}`)
	response := performRequest(handler, http.MethodPost, "http://localhost/api/tmux/sessions", "localhost", "", "application/json", body)
	if response.Code != http.StatusCreated {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
	calls := runner.Calls()
	wantCommand := "codex --yolo --model gpt-5.6-terra -c model_reasoning_effort=high -c service_tier=fast"
	if len(calls) != 5 || calls[3].args[len(calls[3].args)-1] != wantCommand {
		t.Errorf("calls = %#v, want command %q", calls, wantCommand)
	}
}

func TestResizeHandlerDecodesJSONAndReturnsJSON(t *testing.T) {
	runner := &handlerRunner{t: t, outcomes: []handlerRunnerOutcome{
		handlerSuccess("codex-test\t1785230000\t0\t1\n"),
		handlerSuccess("codex-test\t@1\t%7\t/tmp/project\tnode\tcodex\t0\n"),
		handlerSuccess(""),
	}}
	service := newHandlerService(t, runner)
	handler := New(Options{Service: service, BodyLimitBytes: 1024})
	body := bytes.NewBufferString(`{"columns":100,"rows":30}`)
	response := performRequest(handler, http.MethodPost, "http://localhost/api/tmux/sessions/codex-test/resize", "localhost", "", "Application/JSON; charset=UTF-8", body)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["ok"] != true || payload["target"] != "codex-test" || payload["columns"] != float64(100) || payload["rows"] != float64(30) {
		t.Errorf("payload = %#v", payload)
	}
	wantResize := []string{"resize-window", "-t", "@1", "-x", "100", "-y", "30"}
	if calls := runner.Calls(); len(calls) != 3 || !reflect.DeepEqual(calls[2].args, wantResize) {
		t.Errorf("runner calls = %#v, want final argv %q", calls, wantResize)
	}
}

func TestSnapshotHandlerParsesOffsetAndLegacyScrollback(t *testing.T) {
	runner := &handlerRunner{t: t, outcomes: []handlerRunnerOutcome{
		handlerSuccess("codex-test\t1785230000\t0\t1\n"),
		handlerSuccess("codex-test\t@1\t%7\t/tmp/project\tnode\tcodex\t0\n"),
		handlerSuccess("125\t24\t80\n"),
		handlerSuccess("screen\n"),
	}}
	service := newHandlerService(t, runner)
	const origin = "http://localhost:5173"
	handler := New(Options{
		Service: service, BodyLimitBytes: 1024,
		AllowedOrigins: []string{origin}, OriginsExplicit: true,
	})
	response := performRequest(handler, http.MethodGet, "http://localhost/api/tmux/sessions/codex-test/snapshot?scrollback=true&offset=37", "localhost:8787", origin, "", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	if response.Header().Get("Access-Control-Allow-Origin") != origin {
		t.Errorf("Allow-Origin = %q", response.Header().Get("Access-Control-Allow-Origin"))
	}
	var snapshot mux.Snapshot
	if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Target != "codex-test" || snapshot.Content != "screen\n" || !snapshot.History || snapshot.ScrollOffset != 37 || snapshot.AtBottom {
		t.Errorf("snapshot = %#v", snapshot)
	}
	wantCapture := []string{"capture-pane", "-p", "-S", "-37", "-E", "-14", "-t", "%7"}
	calls := runner.Calls()
	if len(calls) != 4 || !reflect.DeepEqual(calls[3].args, wantCapture) {
		t.Fatalf("runner calls = %#v, want final argv %q", calls, wantCapture)
	}
	if calls[3].options.MaxOutputBytes != 2*1024*1024 {
		t.Errorf("capture MaxOutputBytes = %d", calls[3].options.MaxOutputBytes)
	}

	for _, offset := range []string{"-1", "1.5", "+1", "999999999999999999999999999999"} {
		t.Run("invalid offset "+offset, func(t *testing.T) {
			invalid := performRequest(handler, http.MethodGet, "http://localhost/api/tmux/sessions/codex-test/snapshot?offset="+offset, "localhost", "", "", nil)
			if invalid.Code != http.StatusBadRequest || responseErrorCode(t, invalid) != "INVALID_QUERY" {
				t.Errorf("response = %d %s", invalid.Code, invalid.Body.String())
			}
		})
	}
	if len(runner.Calls()) != 4 {
		t.Errorf("invalid offsets invoked tmux; calls = %d, want 4", len(runner.Calls()))
	}
}

func TestHistoryHandlerReturnsCompressedFullPane(t *testing.T) {
	runner := &handlerRunner{t: t, outcomes: []handlerRunnerOutcome{
		handlerSuccess("codex-test\t1785230000\t0\t1\n"),
		handlerSuccess("codex-test\t@1\t%7\t/tmp/project\tnode\tcodex\t0\n"),
		handlerSuccess("3\t2\t80\n"),
		handlerSuccess("old-1\nold-2\nold-3\nlive-1\nlive-2\n"),
	}}
	handler := New(Options{Service: newHandlerService(t, runner), BodyLimitBytes: 1024})
	request := httptest.NewRequest(http.MethodGet, "http://localhost/api/tmux/sessions/codex-test/history", nil)
	request.Header.Set("Accept-Encoding", "gzip")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK || response.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("response = %d, encoding = %q, body = %s", response.Code, response.Header().Get("Content-Encoding"), response.Body.String())
	}
	if !strings.Contains(response.Header().Get("Vary"), "Accept-Encoding") {
		t.Errorf("Vary = %q", response.Header().Get("Vary"))
	}
	reader, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	var history mux.PaneHistory
	if err := json.Unmarshal(decoded, &history); err != nil {
		t.Fatal(err)
	}
	if history.Target != "codex-test" || history.HistorySize != 3 || history.PaneHeight != 2 || history.Content != "old-1\nold-2\nold-3\nlive-1\nlive-2\n" {
		t.Errorf("history = %#v", history)
	}
	wantCapture := []string{"capture-pane", "-p", "-S", "-3", "-E", "1", "-t", "%7"}
	if calls := runner.Calls(); len(calls) != 4 || !reflect.DeepEqual(calls[3].args, wantCapture) {
		t.Fatalf("runner calls = %#v, want final argv %q", calls, wantCapture)
	}
}
