package mux

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"mux-agent/internal/command"
)

type runnerCall struct {
	name    string
	args    []string
	options command.Options
}

type runnerOutcome struct {
	result command.Result
	err    error
}

type scriptedRunner struct {
	t        *testing.T
	mu       sync.Mutex
	calls    []runnerCall
	outcomes []runnerOutcome
}

func newScriptedRunner(t *testing.T, outcomes ...runnerOutcome) *scriptedRunner {
	t.Helper()
	return &scriptedRunner{t: t, outcomes: append([]runnerOutcome(nil), outcomes...)}
}

func successful(stdout string) runnerOutcome {
	return runnerOutcome{result: command.Result{Stdout: stdout}}
}

func failed(err error) runnerOutcome { return runnerOutcome{err: err} }

func (r *scriptedRunner) Run(_ context.Context, name string, args []string, options command.Options) (command.Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	clonedOptions := options
	clonedOptions.Input = append([]byte(nil), options.Input...)
	r.calls = append(r.calls, runnerCall{
		name: name, args: append([]string(nil), args...), options: clonedOptions,
	})
	if len(r.outcomes) == 0 {
		r.t.Errorf("unexpected command: %s %q", name, args)
		return command.Result{}, errors.New("unexpected command")
	}
	outcome := r.outcomes[0]
	r.outcomes = r.outcomes[1:]
	return outcome.result, outcome.err
}

func (r *scriptedRunner) Calls() []runnerCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]runnerCall, len(r.calls))
	copy(result, r.calls)
	return result
}

func newTestService(t *testing.T, runner command.Runner, options func(*Options)) *Service {
	t.Helper()
	configuration := Options{
		AllowedRoots:     []string{t.TempDir()},
		Runner:           runner,
		PromptLimitBytes: 64 * 1024,
		HistoryLimit:     10_000,
		SessionCacheTTL:  time.Minute,
	}
	if options != nil {
		options(&configuration)
	}
	service, err := NewService(configuration)
	if err != nil {
		t.Fatalf("NewService() error = %v", err)
	}
	return service
}

func sessionRows(rows ...string) string { return strings.Join(rows, "\n") + "\n" }

func sessionRow(name string) string { return name + "\t1785230000\t0\t1" }

func paneRow(name, windowID, paneID, directory, current, start string, dead bool) string {
	deadField := "0"
	if dead {
		deadField = "1"
	}
	return strings.Join([]string{name, windowID, paneID, directory, current, start, deadField}, "\t")
}

func requireAPIError(t *testing.T, err error, status int, code string) *APIError {
	t.Helper()
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %v, want *APIError", err)
	}
	if apiErr.Status != status || apiErr.Code != code {
		t.Fatalf("APIError = (%d, %q), want (%d, %q)", apiErr.Status, apiErr.Code, status, code)
	}
	return apiErr
}

func TestListSessionsMergesSessionAndPaneMetadata(t *testing.T) {
	runner := newScriptedRunner(t,
		successful(sessionRows(
			"codex-test\t1785230000\t2\t1",
			"manual\t1785230100\t0\t2",
			"malformed",
		)),
		successful(sessionRows(
			paneRow("codex-test", "@1", "%7", "/tmp/project", "node", "codex", false),
			paneRow("manual", "@2", "%8", "/tmp/manual", "bash", "bash", true),
			paneRow("manual", "@3", "%9", "/tmp/other", "go", "go test", false),
			"invalid\trow",
		)),
	)
	service := newTestService(t, runner, nil)

	sessions, err := service.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("ListSessions() error = %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("len(sessions) = %d, want 2", len(sessions))
	}

	single := sessions[0]
	if single.Name != "codex-test" || single.Target != "codex-test" || !single.Managed {
		t.Errorf("single session identity = %#v", single)
	}
	if single.CreatedAt != 1785230000 || !single.Attached || single.AttachedCount != 2 || single.WindowCount != 1 {
		t.Errorf("single session fields = %#v", single)
	}
	if single.PaneCount != 1 || single.PaneID == nil || *single.PaneID != "%7" || single.WindowID == nil || *single.WindowID != "@1" {
		t.Errorf("single pane fields = %#v", single)
	}
	if single.Directory == nil || *single.Directory != "/tmp/project" || single.CurrentCommand == nil || *single.CurrentCommand != "node" || single.StartCommand == nil || *single.StartCommand != "codex" || single.Dead {
		t.Errorf("single pane metadata = %#v", single)
	}

	multi := sessions[1]
	if multi.Managed || multi.PaneCount != 2 || multi.PaneID != nil || multi.WindowID != nil {
		t.Errorf("multi-pane identity = %#v", multi)
	}
	if multi.Directory == nil || *multi.Directory != "/tmp/manual" || !multi.Dead {
		t.Errorf("multi-pane metadata = %#v", multi)
	}

	calls := runner.Calls()
	wantCalls := [][]string{
		{"list-sessions", "-F", SessionFormat},
		{"list-panes", "-a", "-F", PaneFormat},
	}
	if len(calls) != len(wantCalls) {
		t.Fatalf("runner calls = %d, want %d", len(calls), len(wantCalls))
	}
	for index, want := range wantCalls {
		if calls[index].name != "tmux" || !reflect.DeepEqual(calls[index].args, want) {
			t.Errorf("call[%d] = %s %q, want tmux %q", index, calls[index].name, calls[index].args, want)
		}
	}

	// A cached read must not invoke tmux again and must return a slice the caller
	// cannot resize into the cached slice.
	sessions[0].Name = "mutated"
	cached, err := service.ListSessions(context.Background())
	if err != nil {
		t.Fatalf("cached ListSessions() error = %v", err)
	}
	if cached[0].Name != "codex-test" || len(runner.Calls()) != 2 {
		t.Errorf("cached sessions = %#v, calls = %d", cached, len(runner.Calls()))
	}
}

func TestServiceUsesConfiguredTmuxCommand(t *testing.T) {
	runner := newScriptedRunner(t, failed(&command.Error{
		Command: "tmux", ExitCode: 1, Stderr: "no server running",
	}))
	service := newTestService(t, runner, func(options *Options) {
		options.TmuxCommand = "/custom/bin/tmux"
	})

	if _, err := service.ListSessions(context.Background()); err != nil {
		t.Fatalf("ListSessions() error = %v", err)
	}
	calls := runner.Calls()
	if len(calls) != 1 || calls[0].name != "/custom/bin/tmux" {
		t.Fatalf("tmux command calls = %#v", calls)
	}
}

func TestListSessionsTreatsMissingTmuxServerAsEmpty(t *testing.T) {
	missingServer := func(message string) error {
		return &command.Error{Command: "tmux", Args: []string{"list-sessions"}, ExitCode: 1, Stderr: message}
	}

	t.Run("list sessions", func(t *testing.T) {
		runner := newScriptedRunner(t, failed(missingServer("no server running on /tmp/tmux-501/default")))
		service := newTestService(t, runner, nil)
		sessions, err := service.ListSessions(context.Background())
		if err != nil {
			t.Fatalf("ListSessions() error = %v", err)
		}
		if sessions == nil || len(sessions) != 0 {
			t.Fatalf("sessions = %#v, want non-nil empty slice", sessions)
		}
		if len(runner.Calls()) != 1 {
			t.Fatalf("runner calls = %d, want 1", len(runner.Calls()))
		}
	})

	t.Run("server disappears before panes", func(t *testing.T) {
		runner := newScriptedRunner(t,
			successful(sessionRows(sessionRow("codex-test"))),
			failed(missingServer("failed to connect to server")),
		)
		service := newTestService(t, runner, nil)
		sessions, err := service.ListSessions(context.Background())
		if err != nil {
			t.Fatalf("ListSessions() error = %v", err)
		}
		if sessions == nil || len(sessions) != 0 {
			t.Fatalf("sessions = %#v, want non-nil empty slice", sessions)
		}
	})
}

func TestCreateResumeSessionUsesFixedArgvAndConfiguredHistory(t *testing.T) {
	missing := &command.Error{Command: "tmux", ExitCode: 1, Stderr: "no server running"}
	runner := newScriptedRunner(t,
		failed(missing),
		successful("%41\n"),
		successful(""),
		successful("%42\n"),
		successful(""),
	)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := newTestService(t, runner, func(options *Options) {
		options.AllowedRoots = []string{root}
		options.HistoryLimit = 10_000
		options.SessionCacheTTL = 0
	})

	created, err := service.CreateSession(context.Background(), CreateSessionOptions{Directory: root, Mode: "resume"})
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	name, _ := created["name"].(string)
	if !regexp.MustCompile(`^codex-[0-9a-f]{8}$`).MatchString(name) || created["target"] != name {
		t.Fatalf("created identity = %#v", created)
	}
	calls := runner.Calls()
	want := [][]string{
		{"list-sessions", "-F", SessionFormat},
		{"new-session", "-d", "-P", "-F", "#{pane_id}", "-s", name, "-c", root},
		{"set-option", "-w", "-t", name, "history-limit", "10000"},
		{"split-window", "-d", "-t", "%41", "-c", root, "codex resume"},
		{"kill-pane", "-t", "%41"},
	}
	if len(calls) != len(want) {
		t.Fatalf("calls = %d, want %d: %#v", len(calls), len(want), calls)
	}
	for index := range want {
		if !reflect.DeepEqual(calls[index].args, want[index]) {
			t.Errorf("call[%d] = %q, want %q", index, calls[index].args, want[index])
		}
	}
}

func TestCreateNewSessionBuildsSelectedCodexCommand(t *testing.T) {
	tests := []struct {
		name        string
		options     CreateSessionOptions
		wantCommand string
		wantModel   string
		wantEffort  string
	}{
		{
			name:        "defaults",
			options:     CreateSessionOptions{Mode: "new"},
			wantCommand: "codex --model gpt-5.6-sol -c model_reasoning_effort=ultra",
			wantModel:   "gpt-5.6-sol",
			wantEffort:  "ultra",
		},
		{
			name: "all options",
			options: CreateSessionOptions{
				Mode: "new", Model: "gpt-5.6-terra", ReasoningEffort: "high", Yolo: true, Fast: true,
			},
			wantCommand: "codex --yolo --model gpt-5.6-terra -c model_reasoning_effort=high -c service_tier=fast",
			wantModel:   "gpt-5.6-terra",
			wantEffort:  "high",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			missing := &command.Error{Command: "tmux", ExitCode: 1, Stderr: "no server running"}
			runner := newScriptedRunner(t,
				failed(missing),
				successful("%41\n"),
				successful(""),
				successful("%42\n"),
				successful(""),
			)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			service := newTestService(t, runner, func(options *Options) {
				options.AllowedRoots = []string{root}
				options.SessionCacheTTL = 0
			})
			test.options.Directory = root

			created, err := service.CreateSession(context.Background(), test.options)
			if err != nil {
				t.Fatalf("CreateSession() error = %v", err)
			}
			name, _ := created["name"].(string)
			if created["model"] != test.wantModel || created["reasoningEffort"] != test.wantEffort || created["yolo"] != test.options.Yolo || created["fast"] != test.options.Fast {
				t.Errorf("created options = %#v", created)
			}
			calls := runner.Calls()
			wantSplit := []string{"split-window", "-d", "-t", "%41", "-c", root, test.wantCommand}
			if !regexp.MustCompile(`^codex-[0-9a-f]{8}$`).MatchString(name) || len(calls) != 5 || !reflect.DeepEqual(calls[3].args, wantSplit) {
				t.Errorf("name/calls = %q %#v, want split %q", name, calls, wantSplit)
			}
		})
	}
}

func TestCreateNewSessionRejectsUnsupportedModelOptions(t *testing.T) {
	tests := []struct {
		name     string
		model    string
		effort   string
		wantCode string
	}{
		{name: "model", model: "custom-model", effort: "high", wantCode: "INVALID_MODEL"},
		{name: "effort", model: "gpt-5.6-sol", effort: "extreme", wantCode: "INVALID_REASONING_EFFORT"},
		{name: "luna ultra", model: "gpt-5.6-luna", effort: "ultra", wantCode: "INVALID_REASONING_EFFORT"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			runner := newScriptedRunner(t)
			service := newTestService(t, runner, func(options *Options) {
				options.AllowedRoots = []string{root}
			})
			_, err = service.CreateSession(context.Background(), CreateSessionOptions{
				Directory: root, Mode: "new", Model: test.model, ReasoningEffort: test.effort,
			})
			requireAPIError(t, err, 400, test.wantCode)
			if len(runner.Calls()) != 0 {
				t.Errorf("runner calls = %#v, want none", runner.Calls())
			}
		})
	}
}

func TestCaptureSnapshotBuildsClampedViewportArgv(t *testing.T) {
	runner := newScriptedRunner(t,
		successful(sessionRows(sessionRow("codex-test"))),
		successful(sessionRows(paneRow("codex-test", "@1", "%7", "/tmp/project", "node", "codex", false))),
		successful("125\t40\t100\n"),
		successful("\x1b[32mREADY\x1b[0m\n"),
	)
	service := newTestService(t, runner, nil)

	snapshot, err := service.CaptureSnapshot(context.Background(), "codex-test", 999, false)
	if err != nil {
		t.Fatalf("CaptureSnapshot() error = %v", err)
	}
	if snapshot.Content != "\x1b[32mREADY\x1b[0m\n" || snapshot.ScrollOffset != 125 || snapshot.HistorySize != 125 {
		t.Errorf("snapshot content/history = %#v", snapshot)
	}
	if snapshot.PaneHeight != 40 || snapshot.PaneWidth != 100 || snapshot.AtBottom || !snapshot.History {
		t.Errorf("snapshot viewport = %#v", snapshot)
	}
	if _, err := time.Parse(time.RFC3339Nano, snapshot.CapturedAt); err != nil {
		t.Errorf("CapturedAt = %q: %v", snapshot.CapturedAt, err)
	}

	calls := runner.Calls()
	if !reflect.DeepEqual(calls[2].args, []string{"display-message", "-p", "-t", "%7", ViewportFormat}) {
		t.Errorf("metadata argv = %q", calls[2].args)
	}
	wantCapture := []string{"capture-pane", "-p", "-S", "-125", "-E", "-86", "-t", "%7"}
	if !reflect.DeepEqual(calls[3].args, wantCapture) {
		t.Errorf("capture argv = %q, want %q", calls[3].args, wantCapture)
	}
	if calls[3].options.MaxOutputBytes != markdownLimit {
		t.Errorf("capture MaxOutputBytes = %d, want %d", calls[3].options.MaxOutputBytes, markdownLimit)
	}
}

func TestCaptureSnapshotAtBottomUsesLivePaneArgv(t *testing.T) {
	runner := newScriptedRunner(t,
		successful(sessionRows(sessionRow("codex-test"))),
		successful(sessionRows(paneRow("codex-test", "@1", "%7", "/tmp/project", "node", "codex", false))),
		successful("250\t24\t80\n"),
		successful("live\n"),
	)
	service := newTestService(t, runner, nil)

	snapshot, err := service.CaptureSnapshot(context.Background(), "codex-test", 0, false)
	if err != nil {
		t.Fatalf("CaptureSnapshot() error = %v", err)
	}
	if !reflect.DeepEqual(runner.Calls()[3].args, []string{"capture-pane", "-p", "-t", "%7"}) {
		t.Errorf("capture argv = %q", runner.Calls()[3].args)
	}
	if snapshot.Content != "live\n" || snapshot.ScrollOffset != 0 || !snapshot.AtBottom || snapshot.History {
		t.Errorf("snapshot = %#v", snapshot)
	}
}

func TestCaptureHistoryReadsTheWholePaneBuffer(t *testing.T) {
	runner := newScriptedRunner(t,
		successful(sessionRows(sessionRow("codex-test"))),
		successful(sessionRows(paneRow("codex-test", "@1", "%7", "/tmp/project", "node", "codex", false))),
		successful("125\t24\t80\n"),
		successful("oldest\nlatest\nlive\n"),
	)
	service := newTestService(t, runner, nil)

	history, err := service.CaptureHistory(context.Background(), "codex-test")
	if err != nil {
		t.Fatalf("CaptureHistory() error = %v", err)
	}
	if history.Target != "codex-test" || history.Content != "oldest\nlatest\nlive\n" || history.HistorySize != 125 || history.PaneHeight != 24 || history.PaneWidth != 80 {
		t.Errorf("history = %#v", history)
	}
	if _, err := time.Parse(time.RFC3339Nano, history.CapturedAt); err != nil {
		t.Errorf("CapturedAt = %q: %v", history.CapturedAt, err)
	}
	wantCapture := []string{"capture-pane", "-p", "-S", "-125", "-E", "23", "-t", "%7"}
	calls := runner.Calls()
	if len(calls) != 4 || !reflect.DeepEqual(calls[3].args, wantCapture) {
		t.Fatalf("runner calls = %#v, want final argv %q", calls, wantCapture)
	}
	if calls[3].options.MaxOutputBytes != paneHistoryLimit {
		t.Errorf("capture MaxOutputBytes = %d, want %d", calls[3].options.MaxOutputBytes, paneHistoryLimit)
	}
}

func TestResizeWindowValidatesBoundsAndTargetsWindow(t *testing.T) {
	runner := newScriptedRunner(t,
		successful(sessionRows(sessionRow("codex-test"))),
		successful(sessionRows(paneRow("codex-test", "@41", "%7", "/tmp/project", "node", "codex", false))),
		successful(""),
	)
	service := newTestService(t, runner, nil)
	result, err := service.ResizeWindow(context.Background(), "codex-test", 120, 36)
	if err != nil {
		t.Fatalf("ResizeWindow() error = %v", err)
	}
	wantResult := map[string]any{"ok": true, "target": "codex-test", "columns": 120, "rows": 36}
	if !reflect.DeepEqual(result, wantResult) {
		t.Errorf("ResizeWindow() = %#v, want %#v", result, wantResult)
	}
	wantArgv := []string{"resize-window", "-t", "@41", "-x", "120", "-y", "36"}
	if !reflect.DeepEqual(runner.Calls()[2].args, wantArgv) {
		t.Errorf("resize argv = %q, want %q", runner.Calls()[2].args, wantArgv)
	}

	invalid := []struct {
		name          string
		columns, rows int
		code          string
	}{
		{name: "columns below minimum", columns: minColumns - 1, rows: minRows, code: "INVALID_COLUMNS"},
		{name: "columns above maximum", columns: maxColumns + 1, rows: minRows, code: "INVALID_COLUMNS"},
		{name: "rows below minimum", columns: minColumns, rows: minRows - 1, code: "INVALID_ROWS"},
		{name: "rows above maximum", columns: minColumns, rows: maxRows + 1, code: "INVALID_ROWS"},
	}
	for _, test := range invalid {
		t.Run(test.name, func(t *testing.T) {
			unusedRunner := newScriptedRunner(t)
			invalidService := newTestService(t, unusedRunner, nil)
			_, err := invalidService.ResizeWindow(context.Background(), "codex-test", test.columns, test.rows)
			requireAPIError(t, err, 400, test.code)
			if len(unusedRunner.Calls()) != 0 {
				t.Errorf("invalid dimensions invoked tmux %d times", len(unusedRunner.Calls()))
			}
		})
	}
}

func TestNormalizeKeyUsesStrictAllowlist(t *testing.T) {
	valid := map[string]string{
		" enter ":     "Enter",
		"esc":         "Escape",
		"Escape":      "Escape",
		"arrow-up":    "Up",
		"page_down":   "PageDown",
		"CTRL-C":      "C-c",
		"backspace":   "BSpace",
		"delete":      "DC",
		"space":       "Space",
		"digit-7":     "7",
		"0":           "0",
		"arrow_right": "Right",
	}
	for input, want := range valid {
		t.Run("valid "+input, func(t *testing.T) {
			got, err := NormalizeKey(input)
			if err != nil || got != want {
				t.Fatalf("NormalizeKey(%q) = (%q, %v), want (%q, nil)", input, got, err, want)
			}
		})
	}
	for _, input := range []string{"", "a", "C-a", "; kill-server", "Enter Enter", "$(touch /tmp/pwned)"} {
		t.Run("invalid "+input, func(t *testing.T) {
			_, err := NormalizeKey(input)
			requireAPIError(t, err, 400, "INVALID_KEY")
		})
	}

	unusedRunner := newScriptedRunner(t)
	service := newTestService(t, unusedRunner, nil)
	_, err := service.SendKeys(context.Background(), "codex-test", []string{"; kill-server"})
	requireAPIError(t, err, 400, "INVALID_KEY")
	if len(unusedRunner.Calls()) != 0 {
		t.Errorf("rejected key invoked tmux %d times", len(unusedRunner.Calls()))
	}
}

func TestSendKeysUsesNormalizedTokens(t *testing.T) {
	runner := newScriptedRunner(t,
		successful(sessionRows(sessionRow("codex-test"))),
		successful(sessionRows(paneRow("codex-test", "@1", "%7", "/tmp/project", "node", "codex", false))),
		successful(""),
	)
	service := newTestService(t, runner, nil)
	result, err := service.SendKeys(context.Background(), "codex-test", []string{"arrow-left", "CTRL_C", "digit-4"})
	if err != nil {
		t.Fatalf("SendKeys() error = %v", err)
	}
	wantArgv := []string{"send-keys", "-t", "%7", "Left", "C-c", "4"}
	if !reflect.DeepEqual(runner.Calls()[2].args, wantArgv) {
		t.Errorf("send-keys argv = %q, want %q", runner.Calls()[2].args, wantArgv)
	}
	if result["keysSent"] != 3 {
		t.Errorf("keysSent = %#v, want 3", result["keysSent"])
	}
}

func TestSendPromptPassesTextOnlyOnStdinAndPreservesOrder(t *testing.T) {
	prompt := "中文 ` $() \\\"\\nsecond line"
	runner := newScriptedRunner(t,
		successful(sessionRows(sessionRow("codex-test"))),
		successful(sessionRows(paneRow("codex-test", "@1", "%7", "/tmp/project", "node", "codex", false))),
		successful(""),
		successful(""),
		successful(""),
	)
	service := newTestService(t, runner, nil)
	submit := true
	result, err := service.SendPrompt(context.Background(), "codex-test", &prompt, &submit)
	if err != nil {
		t.Fatalf("SendPrompt() error = %v", err)
	}
	if result["submitted"] != true {
		t.Errorf("submitted = %#v, want true", result["submitted"])
	}

	calls := runner.Calls()
	if len(calls) != 5 {
		t.Fatalf("runner calls = %d, want 5", len(calls))
	}
	load := calls[2]
	if len(load.args) != 4 || load.args[0] != "load-buffer" || load.args[1] != "-b" || load.args[3] != "-" {
		t.Fatalf("load-buffer argv = %q", load.args)
	}
	bufferName := load.args[2]
	if !regexp.MustCompile(`^mux-agent-\d+-[0-9a-f]{12}$`).MatchString(bufferName) {
		t.Errorf("buffer name = %q", bufferName)
	}
	if string(load.options.Input) != prompt {
		t.Errorf("load-buffer stdin = %q, want %q", string(load.options.Input), prompt)
	}
	if strings.Contains(strings.Join(load.args, " "), prompt) {
		t.Error("prompt was interpolated into tmux argv")
	}
	wantPaste := []string{"paste-buffer", "-b", bufferName, "-t", "%7", "-d"}
	if !reflect.DeepEqual(calls[3].args, wantPaste) {
		t.Errorf("paste-buffer argv = %q, want %q", calls[3].args, wantPaste)
	}
	wantEnter := []string{"send-keys", "-t", "%7", "Enter"}
	if !reflect.DeepEqual(calls[4].args, wantEnter) {
		t.Errorf("send-keys argv = %q, want %q", calls[4].args, wantEnter)
	}
}

func TestDirectoryBrowserResolvesInternalSymlinksAndExcludesEscapes(t *testing.T) {
	temp := t.TempDir()
	allowed := filepath.Join(temp, "allowed")
	child := filepath.Join(allowed, "child")
	outside := filepath.Join(temp, "outside")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	internalLink := filepath.Join(allowed, "alias")
	escapingLink := filepath.Join(allowed, "escape")
	if err := os.Symlink(child, internalLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, escapingLink); err != nil {
		t.Fatal(err)
	}
	allowed, err := filepath.EvalSymlinks(allowed)
	if err != nil {
		t.Fatal(err)
	}
	child, err = filepath.EvalSymlinks(child)
	if err != nil {
		t.Fatal(err)
	}
	service := newTestService(t, newScriptedRunner(t), func(options *Options) {
		options.AllowedRoots = []string{allowed}
	})

	listing, err := service.BrowseDirectories(allowed)
	if err != nil {
		t.Fatalf("BrowseDirectories() error = %v", err)
	}
	if listing.Path != allowed || listing.Parent != nil || !reflect.DeepEqual(listing.Roots, []string{allowed}) {
		t.Errorf("listing paths = %#v", listing)
	}
	wantDirectories := []DirectoryEntry{{Name: "alias", Path: child}, {Name: "child", Path: child}}
	if !reflect.DeepEqual(listing.Directories, wantDirectories) {
		t.Errorf("directories = %#v, want %#v", listing.Directories, wantDirectories)
	}
	resolved, err := service.ResolveDirectory(internalLink)
	if err != nil || resolved != child {
		t.Errorf("ResolveDirectory(internal link) = (%q, %v), want (%q, nil)", resolved, err, child)
	}
	_, err = service.ResolveDirectory(escapingLink)
	requireAPIError(t, err, 403, "DIRECTORY_OUTSIDE_ALLOWED_ROOTS")
	_, err = service.ResolveDirectory(outside)
	requireAPIError(t, err, 403, "DIRECTORY_OUTSIDE_ALLOWED_ROOTS")
}

func TestReadMarkdownFileEnforcesPathAndSizeBoundaries(t *testing.T) {
	temp := t.TempDir()
	allowed := filepath.Join(temp, "allowed")
	outside := filepath.Join(temp, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	exactPath := filepath.Join(allowed, "exact.md")
	tooLargePath := filepath.Join(allowed, "too-large.markdown")
	textPath := filepath.Join(allowed, "notes.txt")
	secretPath := filepath.Join(outside, "secret.md")
	if err := os.WriteFile(exactPath, bytes.Repeat([]byte{'a'}, markdownLimit), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tooLargePath, bytes.Repeat([]byte{'b'}, markdownLimit+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(textPath, []byte("not markdown"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte("# secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretPath, filepath.Join(allowed, "escape.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(textPath, filepath.Join(allowed, "disguised.md")); err != nil {
		t.Fatal(err)
	}
	allowed, err := filepath.EvalSymlinks(allowed)
	if err != nil {
		t.Fatal(err)
	}
	exactPath, err = filepath.EvalSymlinks(exactPath)
	if err != nil {
		t.Fatal(err)
	}
	runner := newScriptedRunner(t,
		successful(sessionRows(sessionRow("codex-test"))),
		successful(sessionRows(paneRow("codex-test", "@1", "%7", allowed, "node", "codex", false))),
	)
	service := newTestService(t, runner, func(options *Options) {
		options.AllowedRoots = []string{allowed}
		options.HomeDirectory = allowed
	})

	document, err := service.ReadMarkdownFile(context.Background(), "codex-test", "exact.md")
	if err != nil {
		t.Fatalf("ReadMarkdownFile(exact boundary) error = %v", err)
	}
	if document["size"] != markdownLimit || len(document["content"].(string)) != markdownLimit {
		t.Errorf("exact-boundary document size = %#v / %d", document["size"], len(document["content"].(string)))
	}
	if document["path"] != exactPath {
		t.Errorf("document path = %#v, want %q", document["path"], exactPath)
	}
	if _, err := time.Parse(time.RFC3339Nano, document["modifiedAt"].(string)); err != nil {
		t.Errorf("modifiedAt = %#v: %v", document["modifiedAt"], err)
	}

	tests := []struct {
		path   string
		status int
		code   string
	}{
		{path: "too-large.markdown", status: 413, code: "MARKDOWN_TOO_LARGE"},
		{path: "escape.md", status: 403, code: "MARKDOWN_OUTSIDE_ALLOWED_ROOTS"},
		{path: "disguised.md", status: 400, code: "INVALID_MARKDOWN_EXTENSION"},
		{path: "notes.txt", status: 400, code: "INVALID_MARKDOWN_EXTENSION"},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			_, err := service.ReadMarkdownFile(context.Background(), "codex-test", test.path)
			requireAPIError(t, err, test.status, test.code)
		})
	}
	if len(runner.Calls()) != 2 {
		t.Errorf("cached session lookup invoked tmux %d times, want 2", len(runner.Calls()))
	}
}
