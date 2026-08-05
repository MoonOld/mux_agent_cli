package httpapp

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"mux-agent/internal/mux"
)

type Handler struct {
	service         *mux.Service
	allowedHosts    []string
	allowedOrigins  []string
	originsExplicit bool
	bodyLimitBytes  int64
	static          http.Handler
	logger          *slog.Logger
}

type Options struct {
	Service         *mux.Service
	AllowedHosts    []string
	AllowedOrigins  []string
	OriginsExplicit bool
	BodyLimitBytes  int64
	Static          http.Handler
	Logger          *slog.Logger
}

func New(options Options) http.Handler {
	return &Handler{
		service: options.Service, allowedHosts: append([]string(nil), options.AllowedHosts...),
		allowedOrigins:  append([]string(nil), options.AllowedOrigins...),
		originsExplicit: options.OriginsExplicit, bodyLimitBytes: options.BodyLimitBytes,
		static: options.Static, logger: options.Logger,
	}
}

func jsonResponse(response http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		http.Error(response, "Internal server error", http.StatusInternalServerError)
		return
	}
	response.Header().Set("Content-Type", "application/json; charset=utf-8")
	response.Header().Set("Content-Length", strconv.Itoa(len(body)))
	response.WriteHeader(status)
	_, _ = response.Write(body)
}

func acceptsGzip(value string) bool {
	for _, item := range strings.Split(value, ",") {
		parts := strings.Split(item, ";")
		if !strings.EqualFold(strings.TrimSpace(parts[0]), "gzip") && strings.TrimSpace(parts[0]) != "*" {
			continue
		}
		quality := 1.0
		for _, parameter := range parts[1:] {
			name, raw, found := strings.Cut(strings.TrimSpace(parameter), "=")
			if !found || !strings.EqualFold(strings.TrimSpace(name), "q") {
				continue
			}
			parsed, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
			if err != nil {
				quality = 0
			} else {
				quality = parsed
			}
		}
		if quality > 0 {
			return true
		}
	}
	return false
}

func jsonResponseCompressed(response http.ResponseWriter, request *http.Request, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		http.Error(response, "Internal server error", http.StatusInternalServerError)
		return
	}
	response.Header().Set("Content-Type", "application/json; charset=utf-8")
	response.Header().Add("Vary", "Accept-Encoding")
	if acceptsGzip(request.Header.Get("Accept-Encoding")) {
		var buffer bytes.Buffer
		writer := gzip.NewWriter(&buffer)
		if _, err = writer.Write(body); err == nil {
			err = writer.Close()
		}
		if err == nil && buffer.Len() < len(body) {
			body = buffer.Bytes()
			response.Header().Set("Content-Encoding", "gzip")
		}
	}
	response.Header().Set("Content-Length", strconv.Itoa(len(body)))
	response.WriteHeader(status)
	_, _ = response.Write(body)
}

func errorResponse(response http.ResponseWriter, err error) {
	status, code, message := 500, "INTERNAL_ERROR", "Internal server error"
	var apiError *mux.APIError
	if errors.As(err, &apiError) {
		status, code, message = apiError.Status, apiError.Code, apiError.Message
	}
	jsonResponse(response, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func localHostname(host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func requestHostname(header string) (string, bool) {
	if header == "" || strings.ContainsAny(header, "/?#@") {
		return "", false
	}
	host := header
	if parsedHost, port, err := net.SplitHostPort(header); err == nil {
		parsedPort, portErr := strconv.Atoi(port)
		if portErr != nil || parsedPort < 0 || parsedPort > 65535 {
			return "", false
		}
		host = parsedHost
	} else if strings.HasPrefix(header, "[") && strings.HasSuffix(header, "]") {
		host = strings.Trim(header, "[]")
	} else if strings.Contains(header, ":") {
		return "", false
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if parsed := net.ParseIP(host); parsed != nil {
		host = parsed.String()
	}
	return host, host != ""
}

func (h *Handler) allowedRequestHost(header string) bool {
	host, ok := requestHostname(header)
	if !ok {
		return false
	}
	if localHostname(host) {
		return true
	}
	for _, configured := range h.allowedHosts {
		configured = strings.ToLower(strings.Trim(configured, "[]"))
		if parsed := net.ParseIP(configured); parsed != nil {
			configured = parsed.String()
		}
		if host == configured {
			return true
		}
	}
	return false
}

func defaultLoopbackOrigin(origin string) bool {
	parsed, err := url.Parse(origin)
	return err == nil && parsed.Scheme == "http" && localHostname(parsed.Hostname()) &&
		parsed.User == nil && (parsed.Path == "" || parsed.Path == "/") && parsed.RawQuery == "" && parsed.Fragment == ""
}

func sameOriginRequest(request *http.Request, origin string) bool {
	parsed, err := url.Parse(origin)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	originHost := strings.ToLower(parsed.Hostname())
	requestHost, ok := requestHostname(request.Host)
	if !ok || originHost != requestHost {
		return false
	}
	originPort := parsed.Port()
	if originPort == "" {
		if parsed.Scheme == "https" {
			originPort = "443"
		} else {
			originPort = "80"
		}
	}
	_, requestPort, err := net.SplitHostPort(request.Host)
	if err != nil {
		if request.TLS != nil {
			requestPort = "443"
		} else {
			requestPort = "80"
		}
	}
	return originPort == requestPort
}

func (h *Handler) applyCORS(request *http.Request, response http.ResponseWriter) bool {
	origin := request.Header.Get("Origin")
	if origin == "" {
		return true
	}
	allowed := sameOriginRequest(request, origin)
	if !allowed && !h.originsExplicit {
		allowed = defaultLoopbackOrigin(origin)
	} else if !allowed {
		for _, configured := range h.allowedOrigins {
			if origin == configured {
				allowed = true
				break
			}
		}
	}
	if allowed {
		response.Header().Set("Access-Control-Allow-Origin", origin)
		response.Header().Add("Vary", "Origin")
	}
	return allowed
}

func (h *Handler) readJSON(response http.ResponseWriter, request *http.Request, target any) error {
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if err != nil || strings.ToLower(mediaType) != "application/json" {
		return &mux.APIError{Status: 415, Code: "UNSUPPORTED_MEDIA_TYPE", Message: "Content-Type must be application/json"}
	}
	if request.ContentLength > h.bodyLimitBytes {
		request.Body.Close()
		return &mux.APIError{Status: 413, Code: "BODY_TOO_LARGE", Message: "Request body is too large"}
	}
	request.Body = http.MaxBytesReader(response, request.Body, h.bodyLimitBytes)
	body, err := io.ReadAll(request.Body)
	if err != nil {
		var maxBytesError *http.MaxBytesError
		if errors.As(err, &maxBytesError) {
			return &mux.APIError{Status: 413, Code: "BODY_TOO_LARGE", Message: "Request body is too large"}
		}
		return &mux.APIError{Status: 400, Code: "INVALID_JSON", Message: "Request body is not valid JSON"}
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" || trimmed[0] != '{' || !json.Valid(body) || json.Unmarshal(body, target) != nil {
		return &mux.APIError{Status: 400, Code: "INVALID_JSON", Message: "Request body is not valid JSON"}
	}
	return nil
}

func boolQuery(values url.Values, name string) (bool, error) {
	value, present := values[name]
	if !present || len(value) == 0 {
		return false, nil
	}
	switch value[0] {
	case "1", "true":
		return true, nil
	case "0", "false":
		return false, nil
	default:
		return false, &mux.APIError{Status: 400, Code: "INVALID_QUERY", Message: fmt.Sprintf("%s must be 0, 1, true, or false", name)}
	}
}

func offsetQuery(values url.Values) (int, error) {
	value := values.Get("offset")
	if value == "" {
		return 0, nil
	}
	if strings.Trim(value, "0123456789") != "" {
		return 0, &mux.APIError{Status: 400, Code: "INVALID_QUERY", Message: "offset must be a non-negative integer"}
	}
	parsed, err := strconv.ParseInt(value, 10, 0)
	if err != nil {
		return 0, &mux.APIError{Status: 400, Code: "INVALID_QUERY", Message: "offset must be a non-negative integer"}
	}
	return int(parsed), nil
}

func decodeTarget(encoded string) (string, error) {
	target, err := url.PathUnescape(encoded)
	if err != nil || target == "" || strings.ContainsRune(target, 0) {
		return "", &mux.APIError{Status: 400, Code: "INVALID_TARGET", Message: "Invalid tmux target"}
	}
	return target, nil
}

func (h *Handler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("X-Content-Type-Options", "nosniff")
	if !h.allowedRequestHost(request.Host) {
		errorResponse(response, &mux.APIError{Status: 403, Code: "HOST_FORBIDDEN", Message: "Request host is not allowed"})
		return
	}
	if !h.applyCORS(request, response) {
		errorResponse(response, &mux.APIError{Status: 403, Code: "ORIGIN_FORBIDDEN", Message: "Request origin is not allowed"})
		return
	}
	if request.Method == http.MethodOptions {
		response.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		response.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		response.Header().Set("Access-Control-Max-Age", "600")
		response.WriteHeader(http.StatusNoContent)
		return
	}

	if !strings.HasPrefix(request.URL.Path, "/api/") {
		if h.static != nil && (request.Method == http.MethodGet || request.Method == http.MethodHead) {
			h.static.ServeHTTP(response, request)
			return
		}
		h.fail(response, &mux.APIError{Status: 404, Code: "NOT_FOUND", Message: "Route not found"})
		return
	}

	operationContext, cancel := context.WithTimeout(request.Context(), 15*time.Second)
	defer cancel()
	request = request.WithContext(operationContext)
	if err := h.handleAPI(response, request); err != nil {
		h.fail(response, err)
	}
}

func (h *Handler) fail(response http.ResponseWriter, err error) {
	if errors.Is(err, context.DeadlineExceeded) {
		err = &mux.APIError{Status: 504, Code: "TMUX_TIMEOUT", Message: "tmux command timed out"}
	}
	var apiError *mux.APIError
	if !errors.As(err, &apiError) && h.logger != nil {
		h.logger.Error("unhandled request error", "error", err)
	}
	errorResponse(response, err)
}

func (h *Handler) handleAPI(response http.ResponseWriter, request *http.Request) error {
	ctx := request.Context()
	path := request.URL.Path
	if request.Method == http.MethodGet && path == "/api/health" {
		jsonResponse(response, 200, map[string]bool{"ok": true})
		return nil
	}
	if request.Method == http.MethodGet && path == "/api/directories" {
		listing, err := h.service.BrowseDirectories(request.URL.Query().Get("path"))
		if err != nil {
			return err
		}
		jsonResponse(response, 200, listing)
		return nil
	}
	if path == "/api/tmux/sessions" {
		switch request.Method {
		case http.MethodGet:
			sessions, err := h.service.ListSessions(ctx)
			if err != nil {
				return err
			}
			jsonResponse(response, 200, map[string]any{"sessions": sessions})
			return nil
		case http.MethodPost:
			var input struct {
				Directory       string `json:"directory"`
				Mode            string `json:"mode"`
				Model           string `json:"model"`
				ReasoningEffort string `json:"reasoningEffort"`
				Yolo            bool   `json:"yolo"`
				Fast            bool   `json:"fast"`
			}
			if err := h.readJSON(response, request, &input); err != nil {
				return err
			}
			created, err := h.service.CreateSession(ctx, mux.CreateSessionOptions{
				Directory:       input.Directory,
				Mode:            input.Mode,
				Model:           input.Model,
				ReasoningEffort: input.ReasoningEffort,
				Yolo:            input.Yolo,
				Fast:            input.Fast,
			})
			if err != nil {
				return err
			}
			jsonResponse(response, 201, created)
			return nil
		}
	}

	escapedPath := request.URL.EscapedPath()
	const prefix = "/api/tmux/sessions/"
	if !strings.HasPrefix(escapedPath, prefix) {
		return &mux.APIError{Status: 404, Code: "NOT_FOUND", Message: "Route not found"}
	}
	remainder := strings.TrimPrefix(escapedPath, prefix)
	segments := strings.Split(remainder, "/")
	if len(segments) == 1 && request.Method == http.MethodDelete {
		target, err := decodeTarget(segments[0])
		if err != nil {
			return err
		}
		deleted, err := h.service.DeleteSession(ctx, target)
		if err != nil {
			return err
		}
		jsonResponse(response, 200, deleted)
		return nil
	}
	if len(segments) != 2 {
		return &mux.APIError{Status: 404, Code: "NOT_FOUND", Message: "Route not found"}
	}
	target, err := decodeTarget(segments[0])
	if err != nil {
		return err
	}
	action, err := url.PathUnescape(segments[1])
	if err != nil {
		return &mux.APIError{Status: 404, Code: "NOT_FOUND", Message: "Route not found"}
	}

	switch {
	case request.Method == http.MethodGet && action == "history":
		history, err := h.service.CaptureHistory(ctx, target)
		if err != nil {
			return err
		}
		jsonResponseCompressed(response, request, 200, history)
		return nil
	case request.Method == http.MethodGet && action == "snapshot":
		history, err := boolQuery(request.URL.Query(), "history")
		if err != nil {
			return err
		}
		scrollback, err := boolQuery(request.URL.Query(), "scrollback")
		if err != nil {
			return err
		}
		offset, err := offsetQuery(request.URL.Query())
		if err != nil {
			return err
		}
		snapshot, err := h.service.CaptureSnapshot(ctx, target, offset, history || scrollback)
		if err != nil {
			return err
		}
		jsonResponse(response, 200, snapshot)
		return nil
	case request.Method == http.MethodGet && action == "markdown":
		document, err := h.service.ReadMarkdownFile(ctx, target, request.URL.Query().Get("path"))
		if err != nil {
			return err
		}
		jsonResponse(response, 200, document)
		return nil
	case request.Method == http.MethodPost && action == "prompt":
		var input struct {
			Text   *string `json:"text"`
			Submit *bool   `json:"submit"`
		}
		if err := h.readJSON(response, request, &input); err != nil {
			return err
		}
		result, err := h.service.SendPrompt(ctx, target, input.Text, input.Submit)
		if err != nil {
			return err
		}
		jsonResponse(response, 200, result)
		return nil
	case request.Method == http.MethodPost && action == "keys":
		var input struct {
			Key  *string  `json:"key"`
			Keys []string `json:"keys"`
		}
		if err := h.readJSON(response, request, &input); err != nil {
			return err
		}
		keys := input.Keys
		if keys == nil && input.Key != nil {
			keys = []string{*input.Key}
		}
		result, err := h.service.SendKeys(ctx, target, keys)
		if err != nil {
			return err
		}
		jsonResponse(response, 200, result)
		return nil
	case request.Method == http.MethodPost && action == "resize":
		var input struct {
			Columns int `json:"columns"`
			Rows    int `json:"rows"`
		}
		if err := h.readJSON(response, request, &input); err != nil {
			return err
		}
		result, err := h.service.ResizeWindow(ctx, target, input.Columns, input.Rows)
		if err != nil {
			return err
		}
		jsonResponse(response, 200, result)
		return nil
	default:
		return &mux.APIError{Status: 404, Code: "NOT_FOUND", Message: "Route not found"}
	}
}
