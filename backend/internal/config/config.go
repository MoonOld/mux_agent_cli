package config

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	DefaultHost        = "127.0.0.1"
	DefaultPort        = 8787
	DefaultBodyLimit   = 128 * 1024
	DefaultPromptLimit = 64 * 1024
	DefaultHistory     = 10_000
	accessReadExecute  = 5
)

type Config struct {
	Host             string
	Port             int
	AllowedHosts     []string
	AllowedRoots     []string
	AllowedOrigins   []string
	OriginsExplicit  bool
	BodyLimitBytes   int64
	PromptLimitBytes int
	HistoryLimit     int
	SessionCacheTTL  time.Duration
	MaxCommands      int
	MaxTargetQueue   int
}

func LoadEnvFileIfExists(filename string) error {
	file, err := os.Open(filename)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		name, value, ok := strings.Cut(line, "=")
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if !ok || name == "" {
			return fmt.Errorf("invalid environment line in %s", filename)
		}
		if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
			value = value[1 : len(value)-1]
		} else if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value, err = strconv.Unquote(value)
			if err != nil {
				return fmt.Errorf("invalid quoted value for %s in %s", name, filename)
			}
		}
		if _, exists := os.LookupEnv(name); !exists {
			if err := os.Setenv(name, value); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func splitList(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '\n' })
}

func positiveEnv(name string, fallback int) (int, error) {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return fallback, nil
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return value, nil
}

func isLoopbackHostname(host string) bool {
	host = strings.ToLower(strings.Trim(host, "[]"))
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func normalizeHostname(host string) (string, error) {
	host = strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	if host == "" || strings.ContainsAny(host, " /?#@\t\r\n") {
		return "", fmt.Errorf("invalid hostname: %s", host)
	}
	if parsed := net.ParseIP(host); parsed != nil {
		return parsed.String(), nil
	}
	if strings.Contains(host, ":") {
		return "", fmt.Errorf("invalid hostname: %s", host)
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", fmt.Errorf("invalid hostname: %s", host)
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '-' {
				return "", fmt.Errorf("invalid hostname: %s", host)
			}
		}
	}
	return host, nil
}

func parseAllowedHosts(listenHost string) ([]string, error) {
	items := splitList(os.Getenv("MUX_AGENT_ALLOWED_HOSTS"))
	if listenHost != "0.0.0.0" && listenHost != "::" && listenHost != "" {
		items = append(items, listenHost)
	}
	result := make([]string, 0, len(items))
	seen := make(map[string]bool)
	for _, item := range items {
		host, err := normalizeHostname(item)
		if err != nil {
			return nil, fmt.Errorf("MUX_AGENT_ALLOWED_HOSTS: %w", err)
		}
		if !seen[host] {
			seen[host] = true
			result = append(result, host)
		}
	}
	return result, nil
}

func parseOrigins() ([]string, bool, error) {
	raw, explicit := os.LookupEnv("MUX_AGENT_ALLOWED_ORIGINS")
	if !explicit {
		return nil, false, nil
	}
	origins := make([]string, 0)
	for _, item := range splitList(raw) {
		candidate := strings.TrimSpace(item)
		if candidate == "" {
			continue
		}
		parsed, err := url.Parse(candidate)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
			parsed.Hostname() == "" || parsed.User != nil ||
			(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, true, fmt.Errorf("frontend origin must be an HTTP(S) origin without a path: %s", candidate)
		}
		scheme := strings.ToLower(parsed.Scheme)
		hostname := strings.ToLower(parsed.Hostname())
		port := parsed.Port()
		if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
			port = ""
		}
		host := hostname
		if port != "" {
			host = net.JoinHostPort(hostname, port)
		} else if strings.Contains(hostname, ":") {
			host = "[" + hostname + "]"
		}
		origins = append(origins, scheme+"://"+host)
	}
	return origins, true, nil
}

func resolveRoots(cwd string) ([]string, error) {
	raw, explicit := os.LookupEnv("MUX_AGENT_ALLOWED_ROOTS")
	items := splitList(raw)
	if !explicit {
		items = []string{filepath.Dir(cwd)}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("MUX_AGENT_ALLOWED_ROOTS must contain at least one path")
	}
	roots := make([]string, 0, len(items))
	seen := make(map[string]bool)
	for _, item := range items {
		absolute, err := filepath.Abs(strings.TrimSpace(item))
		if err != nil {
			return nil, err
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("allowed root is not a directory: %s", item)
		}
		if err := syscall.Access(resolved, accessReadExecute); err != nil {
			return nil, fmt.Errorf("allowed root is not readable: %s", item)
		}
		if !seen[resolved] {
			seen[resolved] = true
			roots = append(roots, resolved)
		}
	}
	return roots, nil
}

func Load() (Config, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return Config{}, err
	}
	roots, err := resolveRoots(cwd)
	if err != nil {
		return Config{}, err
	}
	origins, originsExplicit, err := parseOrigins()
	if err != nil {
		return Config{}, err
	}
	port, err := positiveEnv("MUX_AGENT_PORT", DefaultPort)
	if err != nil {
		return Config{}, err
	}
	bodyLimit, err := positiveEnv("MUX_AGENT_BODY_LIMIT_BYTES", DefaultBodyLimit)
	if err != nil {
		return Config{}, err
	}
	promptLimit, err := positiveEnv("MUX_AGENT_PROMPT_LIMIT_BYTES", DefaultPromptLimit)
	if err != nil {
		return Config{}, err
	}
	historyLimit, err := positiveEnv("MUX_AGENT_TMUX_HISTORY_LIMIT", DefaultHistory)
	if err != nil {
		return Config{}, err
	}
	cacheMS, err := positiveEnv("MUX_AGENT_SESSION_CACHE_MS", 750)
	if err != nil {
		return Config{}, err
	}
	maxCommands, err := positiveEnv("MUX_AGENT_MAX_COMMANDS", 8)
	if err != nil {
		return Config{}, err
	}
	maxTargetQueue, err := positiveEnv("MUX_AGENT_MAX_TARGET_QUEUE", 64)
	if err != nil {
		return Config{}, err
	}
	host := os.Getenv("MUX_AGENT_HOST")
	if host == "" {
		host = DefaultHost
	}
	allowedHosts, err := parseAllowedHosts(host)
	if err != nil {
		return Config{}, err
	}
	return Config{
		Host: host, Port: port, AllowedHosts: allowedHosts, AllowedRoots: roots,
		AllowedOrigins: origins, OriginsExplicit: originsExplicit,
		BodyLimitBytes: int64(bodyLimit), PromptLimitBytes: promptLimit,
		HistoryLimit: historyLimit, SessionCacheTTL: time.Duration(cacheMS) * time.Millisecond,
		MaxCommands: maxCommands, MaxTargetQueue: maxTargetQueue,
	}, nil
}
