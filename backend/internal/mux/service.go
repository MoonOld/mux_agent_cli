package mux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"mux-agent/internal/command"
)

const (
	SessionFormat    = "#{session_name}\t#{session_created}\t#{session_attached}\t#{session_windows}"
	PaneFormat       = "#{session_name}\t#{window_id}\t#{pane_id}\t#{pane_current_path}\t#{pane_current_command}\t#{pane_start_command}\t#{pane_dead}"
	ViewportFormat   = "#{history_size}\t#{pane_height}\t#{pane_width}"
	markdownLimit    = 2 * 1024 * 1024
	paneHistoryLimit = 8 * 1024 * 1024
	minColumns       = 40
	maxColumns       = 300
	minRows          = 10
	maxRows          = 120
	accessReadExec   = 5
)

var noTmuxServerPattern = regexp.MustCompile(`(?i)no server running|failed to connect to server|error connecting to .*tmux|no such file or directory.*tmux-[^/\\\s]+`)

type Session struct {
	Target         string  `json:"target"`
	Name           string  `json:"name"`
	CreatedAt      int64   `json:"createdAt"`
	Attached       bool    `json:"attached"`
	AttachedCount  int     `json:"attachedCount"`
	WindowCount    int     `json:"windowCount"`
	Managed        bool    `json:"managed"`
	PaneCount      int     `json:"paneCount"`
	PaneID         *string `json:"paneId"`
	WindowID       *string `json:"windowId"`
	Directory      *string `json:"directory"`
	CurrentCommand *string `json:"currentCommand"`
	StartCommand   *string `json:"startCommand"`
	Dead           bool    `json:"dead"`
}

type pane struct {
	sessionName, windowID, paneID, directory, currentCommand, startCommand string
	dead                                                                   bool
}

type DirectoryEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type DirectoryListing struct {
	Path        string           `json:"path"`
	Parent      *string          `json:"parent"`
	Roots       []string         `json:"roots"`
	Directories []DirectoryEntry `json:"directories"`
}

type Snapshot struct {
	Target       string `json:"target"`
	Content      string `json:"content"`
	History      bool   `json:"history"`
	ScrollOffset int    `json:"scrollOffset"`
	HistorySize  int    `json:"historySize"`
	PaneHeight   int    `json:"paneHeight"`
	PaneWidth    int    `json:"paneWidth"`
	AtBottom     bool   `json:"atBottom"`
	CapturedAt   string `json:"capturedAt"`
}

type PaneHistory struct {
	Target      string `json:"target"`
	Content     string `json:"content"`
	HistorySize int    `json:"historySize"`
	PaneHeight  int    `json:"paneHeight"`
	PaneWidth   int    `json:"paneWidth"`
	CapturedAt  string `json:"capturedAt"`
}

type queueEntry struct {
	token chan struct{}
	refs  int
}

type Service struct {
	allowedRoots     []string
	runner           command.Runner
	tmuxCommand      string
	promptLimitBytes int
	historyLimit     int
	homeDirectory    string
	cacheTTL         time.Duration
	commandSlots     chan struct{}
	maxTargetQueue   int

	cacheMu        sync.Mutex
	cachedSessions []Session
	cacheUntil     time.Time
	queueMu        sync.Mutex
	queues         map[string]*queueEntry
}

type Options struct {
	AllowedRoots     []string
	Runner           command.Runner
	TmuxCommand      string
	PromptLimitBytes int
	HistoryLimit     int
	HomeDirectory    string
	SessionCacheTTL  time.Duration
	MaxCommands      int
	MaxTargetQueue   int
}

func NewService(options Options) (*Service, error) {
	if len(options.AllowedRoots) == 0 {
		return nil, errors.New("MuxService requires at least one allowed root")
	}
	runner := options.Runner
	tmuxCommand := strings.TrimSpace(options.TmuxCommand)
	if tmuxCommand == "" {
		tmuxCommand = "tmux"
		if runner == nil {
			if resolved, err := exec.LookPath(tmuxCommand); err == nil {
				tmuxCommand = resolved
			} else {
				for _, candidate := range []string{"/opt/homebrew/bin/tmux", "/usr/local/bin/tmux"} {
					info, statErr := os.Stat(candidate)
					if statErr == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
						tmuxCommand = candidate
						break
					}
				}
			}
		}
	}
	if runner == nil {
		runner = command.ExecRunner{}
	}
	home := options.HomeDirectory
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	maxCommands := options.MaxCommands
	if maxCommands <= 0 {
		maxCommands = 8
	}
	maxTargetQueue := options.MaxTargetQueue
	if maxTargetQueue <= 0 {
		maxTargetQueue = 64
	}
	promptLimit := options.PromptLimitBytes
	if promptLimit <= 0 {
		promptLimit = 64 * 1024
	}
	historyLimit := options.HistoryLimit
	if historyLimit <= 0 {
		historyLimit = 10_000
	}
	cacheTTL := options.SessionCacheTTL
	if cacheTTL < 0 {
		cacheTTL = 0
	}
	return &Service{
		allowedRoots: append([]string(nil), options.AllowedRoots...), runner: runner,
		tmuxCommand:      tmuxCommand,
		promptLimitBytes: promptLimit, historyLimit: historyLimit,
		homeDirectory: home, cacheTTL: cacheTTL,
		commandSlots: make(chan struct{}, maxCommands), maxTargetQueue: maxTargetQueue,
		queues: make(map[string]*queueEntry),
	}, nil
}

func isWithin(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func (s *Service) isAllowed(candidate string) bool {
	for _, root := range s.allowedRoots {
		if isWithin(root, candidate) {
			return true
		}
	}
	return false
}

func (s *Service) ResolveDirectory(candidate string) (string, error) {
	if strings.TrimSpace(candidate) == "" || !filepath.IsAbs(candidate) {
		return "", apiError(400, "INVALID_DIRECTORY", "directory must be an absolute path")
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", apiError(404, "DIRECTORY_NOT_FOUND", "Directory not found")
		}
		if errors.Is(err, os.ErrPermission) {
			return "", apiError(403, "DIRECTORY_FORBIDDEN", "Directory is not readable")
		}
		return "", err
	}
	if !s.isAllowed(resolved) {
		return "", apiError(403, "DIRECTORY_OUTSIDE_ALLOWED_ROOTS", "Directory is outside the allowed roots")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return "", apiError(403, "DIRECTORY_FORBIDDEN", "Directory is not readable")
		}
		return "", err
	}
	if !info.IsDir() {
		return "", apiError(400, "INVALID_DIRECTORY", "Selected path is not a directory")
	}
	if err := syscall.Access(resolved, accessReadExec); err != nil {
		return "", apiError(403, "DIRECTORY_FORBIDDEN", "Directory is not readable")
	}
	return resolved, nil
}

func (s *Service) BrowseDirectories(candidate string) (DirectoryListing, error) {
	if candidate == "" {
		candidate = s.allowedRoots[0]
	}
	selected, err := s.ResolveDirectory(candidate)
	if err != nil {
		return DirectoryListing{}, err
	}
	entries, err := os.ReadDir(selected)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return DirectoryListing{}, apiError(403, "DIRECTORY_FORBIDDEN", "Directory is not readable")
		}
		return DirectoryListing{}, err
	}
	directories := make([]DirectoryEntry, 0)
	for _, entry := range entries {
		if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		resolved, resolveErr := filepath.EvalSymlinks(filepath.Join(selected, entry.Name()))
		if resolveErr != nil || !s.isAllowed(resolved) {
			continue
		}
		info, statErr := os.Stat(resolved)
		if statErr != nil || !info.IsDir() {
			continue
		}
		if syscall.Access(resolved, accessReadExec) != nil {
			continue
		}
		directories = append(directories, DirectoryEntry{Name: entry.Name(), Path: resolved})
	}
	sort.Slice(directories, func(i, j int) bool {
		return strings.ToLower(directories[i].Name) < strings.ToLower(directories[j].Name)
	})
	var parent *string
	parentCandidate := filepath.Dir(selected)
	if parentCandidate != selected && s.isAllowed(parentCandidate) {
		parent = &parentCandidate
	}
	return DirectoryListing{Path: selected, Parent: parent, Roots: append([]string(nil), s.allowedRoots...), Directories: directories}, nil
}

func (s *Service) run(ctx context.Context, args []string, options command.Options) (command.Result, error) {
	commandContext, cancel := context.WithTimeout(ctx, command.DefaultTimeout)
	defer cancel()
	select {
	case s.commandSlots <- struct{}{}:
		defer func() { <-s.commandSlots }()
	case <-commandContext.Done():
		if errors.Is(commandContext.Err(), context.DeadlineExceeded) {
			return command.Result{}, &command.Error{Command: s.tmuxCommand, Args: args, Code: "COMMAND_TIMEOUT", Cause: context.DeadlineExceeded}
		}
		return command.Result{}, commandContext.Err()
	}
	if options.MaxOutputBytes == 0 {
		options.MaxOutputBytes = 2 * 1024 * 1024
	}
	result, err := s.runner.Run(commandContext, s.tmuxCommand, args, options)
	if err != nil {
		return result, err
	}
	if result.ExitCode != 0 {
		return result, &command.Error{Command: s.tmuxCommand, Args: args, ExitCode: result.ExitCode, Stdout: result.Stdout, Stderr: result.Stderr}
	}
	return result, nil
}

func commandText(err error) string {
	var commandError *command.Error
	if errors.As(err, &commandError) {
		return commandError.Stderr + " " + commandError.Error()
	}
	return err.Error()
}

func noTmuxServer(err error) bool {
	return err != nil && noTmuxServerPattern.MatchString(commandText(err))
}

func publicCommandFailure(err error) error {
	var commandError *command.Error
	if errors.As(err, &commandError) {
		if commandError.Code == "COMMAND_NOT_FOUND" || errors.Is(commandError.Cause, os.ErrNotExist) {
			return apiError(503, "TMUX_UNAVAILABLE", "tmux is not installed")
		}
		if commandError.Code == "COMMAND_TIMEOUT" {
			return apiError(504, "TMUX_TIMEOUT", "tmux command timed out")
		}
	}
	return apiError(502, "TMUX_COMMAND_FAILED", "tmux command failed")
}

func parseInt(value string) int {
	parsed, _ := strconv.Atoi(value)
	return parsed
}

func parseSessionRows(output string) []Session {
	result := make([]Session, 0)
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 4 || fields[0] == "" {
			continue
		}
		attached := parseInt(fields[2])
		result = append(result, Session{Target: fields[0], Name: fields[0], CreatedAt: int64(parseInt(fields[1])), Attached: attached > 0, AttachedCount: attached, WindowCount: parseInt(fields[3]), Managed: strings.HasPrefix(fields[0], "codex-")})
	}
	return result
}

func parsePaneRows(output string) []pane {
	result := make([]pane, 0)
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 7 || fields[0] == "" || fields[2] == "" {
			continue
		}
		result = append(result, pane{sessionName: fields[0], windowID: fields[1], paneID: fields[2], directory: fields[3], currentCommand: fields[4], startCommand: fields[5], dead: fields[6] == "1"})
	}
	return result
}

func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneSessions(input []Session) []Session {
	result := make([]Session, len(input))
	for index, session := range input {
		result[index] = session
		result[index].PaneID = cloneString(session.PaneID)
		result[index].WindowID = cloneString(session.WindowID)
		result[index].Directory = cloneString(session.Directory)
		result[index].CurrentCommand = cloneString(session.CurrentCommand)
		result[index].StartCommand = cloneString(session.StartCommand)
	}
	return result
}

func (s *Service) invalidateSessions() {
	s.cacheMu.Lock()
	s.cacheUntil = time.Time{}
	s.cachedSessions = nil
	s.cacheMu.Unlock()
}

func (s *Service) ListSessions(ctx context.Context) ([]Session, error) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if time.Now().Before(s.cacheUntil) {
		return cloneSessions(s.cachedSessions), nil
	}
	sessionsResult, err := s.run(ctx, []string{"list-sessions", "-F", SessionFormat}, command.Options{})
	if err != nil {
		if noTmuxServer(err) {
			s.cachedSessions = []Session{}
			s.cacheUntil = time.Now().Add(s.cacheTTL)
			return []Session{}, nil
		}
		return nil, publicCommandFailure(err)
	}
	sessions := parseSessionRows(sessionsResult.Stdout)
	if len(sessions) == 0 {
		s.cachedSessions = []Session{}
		s.cacheUntil = time.Now().Add(s.cacheTTL)
		return []Session{}, nil
	}
	panesResult, err := s.run(ctx, []string{"list-panes", "-a", "-F", PaneFormat}, command.Options{})
	if err != nil {
		if noTmuxServer(err) {
			return []Session{}, nil
		}
		return nil, publicCommandFailure(err)
	}
	panesBySession := make(map[string][]pane)
	for _, item := range parsePaneRows(panesResult.Stdout) {
		panesBySession[item.sessionName] = append(panesBySession[item.sessionName], item)
	}
	for index := range sessions {
		panes := panesBySession[sessions[index].Name]
		sessions[index].PaneCount = len(panes)
		if len(panes) == 1 {
			item := panes[0]
			sessions[index].PaneID = &item.paneID
			sessions[index].WindowID = &item.windowID
			sessions[index].Directory = &item.directory
			sessions[index].CurrentCommand = &item.currentCommand
			sessions[index].StartCommand = &item.startCommand
			sessions[index].Dead = item.dead
		} else if len(panes) > 0 {
			item := panes[0]
			sessions[index].Directory = &item.directory
			sessions[index].CurrentCommand = &item.currentCommand
			sessions[index].StartCommand = &item.startCommand
			sessions[index].Dead = item.dead
		}
	}
	s.cachedSessions = cloneSessions(sessions)
	s.cacheUntil = time.Now().Add(s.cacheTTL)
	return cloneSessions(sessions), nil
}

func (s *Service) requireSession(ctx context.Context, target string, requireSinglePane bool) (Session, error) {
	if target == "" {
		return Session{}, apiError(400, "INVALID_TARGET", "Invalid tmux target")
	}
	sessions, err := s.ListSessions(ctx)
	if err != nil {
		return Session{}, err
	}
	for _, session := range sessions {
		if session.Name != target {
			continue
		}
		if requireSinglePane && session.PaneCount != 1 {
			return Session{}, apiError(409, "SESSION_NOT_SINGLE_PANE", "The tmux session must contain exactly one pane")
		}
		return session, nil
	}
	return Session{}, apiError(404, "SESSION_NOT_FOUND", "tmux session not found")
}

func randomHex(bytes int) (string, error) {
	buffer := make([]byte, bytes)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}

const (
	DefaultCodexModel           = "gpt-5.6-sol"
	DefaultCodexReasoningEffort = "ultra"
)

type CreateSessionOptions struct {
	Directory       string
	Mode            string
	Model           string
	ReasoningEffort string
	Yolo            bool
	Fast            bool
}

var codexModelEfforts = map[string]map[string]bool{
	"gpt-5.6-sol": {
		"low": true, "medium": true, "high": true, "xhigh": true, "max": true, "ultra": true,
	},
	"gpt-5.6-terra": {
		"low": true, "medium": true, "high": true, "xhigh": true, "max": true, "ultra": true,
	},
	"gpt-5.6-luna": {
		"low": true, "medium": true, "high": true, "xhigh": true, "max": true,
	},
}

func normalizeCodexLaunch(options CreateSessionOptions) (model, effort, commandName string, err error) {
	if options.Mode == "resume" {
		return "", "", "codex resume", nil
	}

	model = options.Model
	if model == "" {
		model = DefaultCodexModel
	}
	supportedEfforts, ok := codexModelEfforts[model]
	if !ok {
		return "", "", "", apiError(400, "INVALID_MODEL", "model is not supported")
	}

	effort = options.ReasoningEffort
	if effort == "" {
		effort = DefaultCodexReasoningEffort
	}
	if !supportedEfforts[effort] {
		return "", "", "", apiError(400, "INVALID_REASONING_EFFORT", "reasoningEffort is not supported by the selected model")
	}

	parts := []string{"codex"}
	if options.Yolo {
		parts = append(parts, "--yolo")
	}
	parts = append(parts, "--model", model, "-c", "model_reasoning_effort="+effort)
	if options.Fast {
		parts = append(parts, "-c", "service_tier=fast")
	}
	return model, effort, strings.Join(parts, " "), nil
}

func (s *Service) CreateSession(ctx context.Context, options CreateSessionOptions) (map[string]any, error) {
	resolved, err := s.ResolveDirectory(options.Directory)
	if err != nil {
		return nil, err
	}
	if options.Mode != "new" && options.Mode != "resume" {
		return nil, apiError(400, "INVALID_MODE", `mode must be either "new" or "resume"`)
	}
	model, effort, commandName, err := normalizeCodexLaunch(options)
	if err != nil {
		return nil, err
	}
	existing, err := s.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]bool)
	for _, session := range existing {
		names[session.Name] = true
	}
	name := ""
	for attempt := 0; attempt < 20; attempt++ {
		id, randomErr := randomHex(4)
		if randomErr != nil {
			return nil, randomErr
		}
		candidate := "codex-" + id
		if !names[candidate] {
			name = candidate
			break
		}
	}
	if name == "" {
		return nil, apiError(503, "SESSION_NAME_UNAVAILABLE", "Unable to allocate a tmux session name")
	}
	bootstrap := ""
	createdSession := false
	created, err := s.run(ctx, []string{"new-session", "-d", "-P", "-F", "#{pane_id}", "-s", name, "-c", resolved}, command.Options{})
	if err == nil {
		createdSession = true
		bootstrap = strings.TrimSpace(created.Stdout)
		if matched, _ := regexp.MatchString(`^%\d+$`, bootstrap); !matched {
			err = errors.New("tmux did not return the bootstrap pane id")
		}
	}
	if err == nil {
		_, err = s.run(ctx, []string{"set-option", "-w", "-t", name, "history-limit", strconv.Itoa(s.historyLimit)}, command.Options{})
	}
	if err == nil {
		_, err = s.run(ctx, []string{"split-window", "-d", "-t", bootstrap, "-c", resolved, commandName}, command.Options{})
	}
	if err == nil {
		_, err = s.run(ctx, []string{"kill-pane", "-t", bootstrap}, command.Options{})
	}
	if err != nil {
		if createdSession {
			_, _ = s.run(context.Background(), []string{"kill-session", "-t", name}, command.Options{})
		}
		return nil, publicCommandFailure(err)
	}
	s.invalidateSessions()
	result := map[string]any{"target": name, "name": name, "directory": resolved, "mode": options.Mode, "managed": true}
	if options.Mode == "new" {
		result["model"] = model
		result["reasoningEffort"] = effort
		result["yolo"] = options.Yolo
		result["fast"] = options.Fast
	}
	return result, nil
}

func parseViewport(output string) (history, height, width int, err error) {
	fields := strings.Split(strings.TrimSpace(output), "\t")
	if len(fields) != 3 {
		return 0, 0, 0, apiError(502, "TMUX_INVALID_RESPONSE", "tmux returned invalid pane dimensions")
	}
	values := make([]int, 3)
	for index, field := range fields {
		if field == "" || strings.Trim(field, "0123456789") != "" {
			return 0, 0, 0, apiError(502, "TMUX_INVALID_RESPONSE", "tmux returned invalid pane dimensions")
		}
		values[index], err = strconv.Atoi(field)
		if err != nil {
			return 0, 0, 0, apiError(502, "TMUX_INVALID_RESPONSE", "tmux returned invalid pane dimensions")
		}
	}
	if values[1] < 1 || values[2] < 1 {
		return 0, 0, 0, apiError(502, "TMUX_INVALID_RESPONSE", "tmux returned invalid pane dimensions")
	}
	return values[0], values[1], values[2], nil
}

func (s *Service) CaptureSnapshot(ctx context.Context, target string, offset int, history bool) (Snapshot, error) {
	if offset < 0 {
		return Snapshot{}, apiError(400, "INVALID_SCROLL_OFFSET", "offset must be a non-negative integer")
	}
	session, err := s.requireSession(ctx, target, true)
	if err != nil {
		return Snapshot{}, err
	}
	metadata, err := s.run(ctx, []string{"display-message", "-p", "-t", *session.PaneID, ViewportFormat}, command.Options{})
	if err != nil {
		return Snapshot{}, publicCommandFailure(err)
	}
	historySize, paneHeight, paneWidth, err := parseViewport(metadata.Stdout)
	if err != nil {
		return Snapshot{}, err
	}
	scrollOffset := min(offset, historySize)
	args := []string{"capture-pane", "-p"}
	if scrollOffset > 0 {
		args = append(args, "-S", strconv.Itoa(-scrollOffset), "-E", strconv.Itoa(paneHeight-1-scrollOffset))
	}
	args = append(args, "-t", *session.PaneID)
	captured, err := s.run(ctx, args, command.Options{MaxOutputBytes: markdownLimit})
	if err != nil {
		return Snapshot{}, publicCommandFailure(err)
	}
	return Snapshot{Target: session.Name, Content: captured.Stdout, History: history || scrollOffset > 0, ScrollOffset: scrollOffset, HistorySize: historySize, PaneHeight: paneHeight, PaneWidth: paneWidth, AtBottom: scrollOffset == 0, CapturedAt: time.Now().UTC().Format(time.RFC3339Nano)}, nil
}

func (s *Service) CaptureHistory(ctx context.Context, target string) (PaneHistory, error) {
	session, err := s.requireSession(ctx, target, true)
	if err != nil {
		return PaneHistory{}, err
	}
	metadata, err := s.run(ctx, []string{"display-message", "-p", "-t", *session.PaneID, ViewportFormat}, command.Options{})
	if err != nil {
		return PaneHistory{}, publicCommandFailure(err)
	}
	historySize, paneHeight, paneWidth, err := parseViewport(metadata.Stdout)
	if err != nil {
		return PaneHistory{}, err
	}
	args := []string{"capture-pane", "-p"}
	if historySize > 0 {
		args = append(args, "-S", strconv.Itoa(-historySize), "-E", strconv.Itoa(paneHeight-1))
	}
	args = append(args, "-t", *session.PaneID)
	captured, err := s.run(ctx, args, command.Options{MaxOutputBytes: paneHistoryLimit})
	if err != nil {
		return PaneHistory{}, publicCommandFailure(err)
	}
	return PaneHistory{
		Target: session.Name, Content: captured.Stdout, HistorySize: historySize,
		PaneHeight: paneHeight, PaneWidth: paneWidth,
		CapturedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func validateDimension(value, minimum, maximum int, name string) error {
	if value < minimum || value > maximum {
		return invalidField("INVALID_"+strings.ToUpper(name), "%s must be an integer between %d and %d", name, minimum, maximum)
	}
	return nil
}

func (s *Service) ResizeWindow(ctx context.Context, target string, columns, rows int) (map[string]any, error) {
	if err := validateDimension(columns, minColumns, maxColumns, "columns"); err != nil {
		return nil, err
	}
	if err := validateDimension(rows, minRows, maxRows, "rows"); err != nil {
		return nil, err
	}
	session, err := s.requireSession(ctx, target, true)
	if err != nil {
		return nil, err
	}
	if _, err = s.run(ctx, []string{"resize-window", "-t", *session.WindowID, "-x", strconv.Itoa(columns), "-y", strconv.Itoa(rows)}, command.Options{}); err != nil {
		return nil, publicCommandFailure(err)
	}
	return map[string]any{"ok": true, "target": session.Name, "columns": columns, "rows": rows}, nil
}

func isMarkdownPath(candidate string) bool {
	extension := strings.ToLower(filepath.Ext(candidate))
	return extension == ".md" || extension == ".markdown"
}

func (s *Service) ReadMarkdownFile(ctx context.Context, target, requestedPath string) (map[string]any, error) {
	if strings.TrimSpace(requestedPath) == "" || strings.ContainsRune(requestedPath, 0) {
		return nil, apiError(400, "INVALID_MARKDOWN_PATH", "A Markdown file path is required")
	}
	if !isMarkdownPath(requestedPath) {
		return nil, apiError(400, "INVALID_MARKDOWN_EXTENSION", "Only .md and .markdown files can be previewed")
	}
	session, err := s.requireSession(ctx, target, true)
	if err != nil {
		return nil, err
	}
	if session.Directory == nil || *session.Directory == "" {
		return nil, apiError(409, "SESSION_DIRECTORY_UNAVAILABLE", "The tmux pane directory is unavailable")
	}
	expanded := requestedPath
	if strings.HasPrefix(expanded, "~/") {
		expanded = filepath.Join(s.homeDirectory, strings.TrimPrefix(expanded, "~/"))
	}
	candidate := expanded
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(*session.Directory, candidate)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(candidate))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, apiError(404, "MARKDOWN_NOT_FOUND", "Markdown file not found")
		}
		if errors.Is(err, os.ErrPermission) {
			return nil, apiError(403, "MARKDOWN_FORBIDDEN", "Markdown file is not readable")
		}
		return nil, err
	}
	if !s.isAllowed(resolved) {
		return nil, apiError(403, "MARKDOWN_OUTSIDE_ALLOWED_ROOTS", "Markdown file is outside the allowed roots")
	}
	if !isMarkdownPath(resolved) {
		return nil, apiError(400, "INVALID_MARKDOWN_EXTENSION", "Only .md and .markdown files can be previewed")
	}
	var rootPath string
	for _, root := range s.allowedRoots {
		if isWithin(root, resolved) {
			rootPath = root
			break
		}
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	relative, _ := filepath.Rel(rootPath, resolved)
	file, err := root.OpenFile(relative, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, apiError(404, "MARKDOWN_NOT_FOUND", "Markdown file not found")
		}
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.ELOOP) {
			return nil, apiError(403, "MARKDOWN_FORBIDDEN", "Markdown file is not readable")
		}
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, apiError(400, "INVALID_MARKDOWN_FILE", "Markdown path must reference a regular file")
	}
	if info.Size() > markdownLimit {
		return nil, apiError(413, "MARKDOWN_TOO_LARGE", "Markdown file is too large to preview")
	}
	content, err := io.ReadAll(io.LimitReader(file, info.Size()))
	if err != nil {
		return nil, err
	}
	return map[string]any{"target": session.Name, "path": resolved, "content": string(content), "size": len(content), "modifiedAt": info.ModTime().UTC().Format(time.RFC3339Nano)}, nil
}

func (s *Service) lockTarget(ctx context.Context, target string) (func(), error) {
	s.queueMu.Lock()
	entry := s.queues[target]
	if entry == nil {
		entry = &queueEntry{token: make(chan struct{}, 1)}
		entry.token <- struct{}{}
		s.queues[target] = entry
	}
	if entry.refs >= s.maxTargetQueue {
		s.queueMu.Unlock()
		return nil, apiError(429, "TARGET_QUEUE_FULL", "Too many pending operations for this tmux target")
	}
	entry.refs++
	s.queueMu.Unlock()
	select {
	case <-entry.token:
	case <-ctx.Done():
		s.queueMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(s.queues, target)
		}
		s.queueMu.Unlock()
		return nil, ctx.Err()
	}
	return func() {
		entry.token <- struct{}{}
		s.queueMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(s.queues, target)
		}
		s.queueMu.Unlock()
	}, nil
}

func NormalizeKey(key string) (string, error) {
	normalized := strings.ReplaceAll(strings.ToUpper(strings.TrimSpace(key)), "-", "_")
	keys := map[string]string{"ENTER": "Enter", "ESC": "Escape", "ESCAPE": "Escape", "TAB": "Tab", "ARROW_UP": "Up", "UP": "Up", "ARROW_DOWN": "Down", "DOWN": "Down", "ARROW_LEFT": "Left", "LEFT": "Left", "ARROW_RIGHT": "Right", "RIGHT": "Right", "PAGE_UP": "PageUp", "PAGE_DOWN": "PageDown", "CTRL_C": "C-c", "CTRL_D": "C-d", "BACKSPACE": "BSpace", "DELETE": "DC", "SPACE": "Space"}
	for digit := 0; digit <= 9; digit++ {
		value := strconv.Itoa(digit)
		keys[value], keys["DIGIT_"+value] = value, value
	}
	if token, ok := keys[normalized]; ok {
		return token, nil
	}
	return "", apiError(400, "INVALID_KEY", fmt.Sprintf("Unsupported key: %s", key))
}

func (s *Service) SendPrompt(ctx context.Context, target string, text *string, submit *bool) (map[string]any, error) {
	if text == nil {
		return nil, apiError(400, "INVALID_PROMPT", "text must be a string")
	}
	if len([]byte(*text)) > s.promptLimitBytes {
		return nil, apiError(413, "PROMPT_TOO_LARGE", "Prompt is too large")
	}
	shouldSubmit := true
	if submit != nil {
		shouldSubmit = *submit
	}
	unlock, err := s.lockTarget(ctx, target)
	if err != nil {
		return nil, err
	}
	defer unlock()
	session, err := s.requireSession(ctx, target, true)
	if err != nil {
		return nil, err
	}
	id, err := randomHex(6)
	if err != nil {
		return nil, err
	}
	bufferName := fmt.Sprintf("mux-agent-%d-%s", os.Getpid(), id)
	pasted := false
	_, err = s.run(ctx, []string{"load-buffer", "-b", bufferName, "-"}, command.Options{Input: []byte(*text)})
	if err == nil {
		_, err = s.run(ctx, []string{"paste-buffer", "-b", bufferName, "-t", *session.PaneID, "-d"}, command.Options{})
		pasted = err == nil
	}
	if err == nil && shouldSubmit {
		timer := time.NewTimer(75 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			err = ctx.Err()
		case <-timer.C:
			_, err = s.run(ctx, []string{"send-keys", "-t", *session.PaneID, "Enter"}, command.Options{})
		}
	}
	if err != nil {
		if !pasted {
			_, _ = s.run(context.Background(), []string{"delete-buffer", "-b", bufferName}, command.Options{})
		}
		if _, ok := err.(*APIError); ok {
			return nil, err
		}
		return nil, publicCommandFailure(err)
	}
	return map[string]any{"ok": true, "target": session.Name, "submitted": shouldSubmit}, nil
}

func (s *Service) SendKeys(ctx context.Context, target string, requested []string) (map[string]any, error) {
	if len(requested) == 0 || len(requested) > 32 {
		return nil, apiError(400, "INVALID_KEYS", "Provide between 1 and 32 supported keys")
	}
	tokens := make([]string, len(requested))
	for index, key := range requested {
		token, err := NormalizeKey(key)
		if err != nil {
			return nil, err
		}
		tokens[index] = token
	}
	unlock, err := s.lockTarget(ctx, target)
	if err != nil {
		return nil, err
	}
	defer unlock()
	session, err := s.requireSession(ctx, target, true)
	if err != nil {
		return nil, err
	}
	args := append([]string{"send-keys", "-t", *session.PaneID}, tokens...)
	if _, err = s.run(ctx, args, command.Options{}); err != nil {
		return nil, publicCommandFailure(err)
	}
	return map[string]any{"ok": true, "target": session.Name, "keysSent": len(tokens)}, nil
}

func (s *Service) DeleteSession(ctx context.Context, target string) (map[string]any, error) {
	unlock, err := s.lockTarget(ctx, target)
	if err != nil {
		return nil, err
	}
	defer unlock()
	session, err := s.requireSession(ctx, target, false)
	if err != nil {
		return nil, err
	}
	if _, err = s.run(ctx, []string{"kill-session", "-t", session.Name}, command.Options{}); err != nil {
		return nil, publicCommandFailure(err)
	}
	s.invalidateSessions()
	return map[string]any{"ok": true, "target": session.Name}, nil
}
