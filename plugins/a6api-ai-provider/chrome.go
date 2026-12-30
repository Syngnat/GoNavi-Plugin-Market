package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

const (
	// chromeEnvOverride points the launcher at a Chrome the user installed elsewhere.
	chromeEnvOverride = "GONAVI_A6API_CHROME"
	chromeProfileName = "chrome-profile"
	sessionFileName   = "session.json"
	// loginURL opens A6API via the sponsor entry URL which redirects to the active
	// A6API panel while preserving the affiliate tag; users can sign in with GitHub
	// OAuth, Google OIDC, or email/password.
	loginURL          = "https://a6api.ai/?auth=register&aff=oGEr"
	chromeStartBudget = 8 * time.Second
	chromeProbeTime   = 2 * time.Second
	chromeProbePause  = 150 * time.Millisecond
)

var (
	errChromeMissing = errors.New("chrome executable not found")
	errChromeLaunch  = errors.New("chrome did not expose a debugging port")
)

type chromeCandidate struct {
	path   string
	lookup bool
}

type chromeLauncher struct {
	dataDir string
	mu      sync.Mutex
	process *os.Process
}

func newChromeLauncher(dataDir string) *chromeLauncher {
	return &chromeLauncher{dataDir: dataDir}
}

type sessionState struct {
	Port    int    `json:"port"`
	PID     int    `json:"pid"`
	Profile string `json:"profile"`
}

func (l *chromeLauncher) ensure(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if state, ok := readSession(l.dataDir); ok && probeCDP(state.Port) {
		if probeOpenPage(state.Port) {
			return nil
		}
		l.stopLocked(state)
		waitForCDPStop(ctx, state.Port)
	}
	return l.start(ctx)
}

func (l *chromeLauncher) start(ctx context.Context) error {
	executable, err := resolveChrome(runtime.GOOS, os.Getenv, exec.LookPath, pathExists)
	if err != nil {
		return err
	}
	port, err := freePort()
	if err != nil {
		return errChromeLaunch
	}
	profile := filepath.Join(l.dataDir, chromeProfileName)
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return errChromeLaunch
	}
	command := exec.Command(executable,
		"--remote-debugging-port="+strconv.Itoa(port),
		"--user-data-dir="+profile,
		"--no-first-run",
		"--no-default-browser-check",
		loginURL)
	command.SysProcAttr = chromeSysProcAttr()
	command.Stdout, command.Stderr = nil, nil
	if err := command.Start(); err != nil {
		return errChromeLaunch
	}
	l.process = command.Process
	state := sessionState{Port: port, PID: command.Process.Pid, Profile: profile}
	if err := writeJSONFile(filepath.Join(l.dataDir, sessionFileName), state); err != nil {
		_ = command.Process.Kill()
		return errChromeLaunch
	}
	if !waitForCDP(ctx, port) {
		_ = command.Process.Kill()
		_ = os.Remove(filepath.Join(l.dataDir, sessionFileName))
		return errChromeLaunch
	}
	return nil
}

func (l *chromeLauncher) stop() {
	l.mu.Lock()
	state, ok := readSession(l.dataDir)
	if !ok {
		l.process = nil
		l.mu.Unlock()
		_ = os.Remove(filepath.Join(l.dataDir, sessionFileName))
		return
	}
	l.stopLocked(state)
	l.mu.Unlock()
}

func (l *chromeLauncher) stopLocked(state sessionState) {
	process := l.process
	l.process = nil
	_ = os.Remove(filepath.Join(l.dataDir, sessionFileName))
	if process != nil && process.Pid == state.PID {
		_ = process.Kill()
		_, _ = process.Wait()
		return
	}
	closeChrome(state.Port)
}

func closeChrome(port int) bool {
	if port <= 0 || port > 65535 {
		return false
	}
	endpoint, err := browserSocket(port)
	if err != nil {
		return false
	}
	conn, err := dialWebSocket(endpoint)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close() }()
	payload := []byte(`{"id":1,"method":"Browser.close"}`)
	return conn.writeFrame(wsOpcodeText, payload) == nil
}

func readSession(dataDir string) (sessionState, bool) {
	raw, err := os.ReadFile(filepath.Join(dataDir, sessionFileName))
	if err != nil {
		return sessionState{}, false
	}
	var state sessionState
	if json.Unmarshal(raw, &state) != nil || state.Port <= 0 || state.Port > 65535 || state.PID < 0 {
		return sessionState{}, false
	}
	return state, true
}

func waitForCDP(ctx context.Context, port int) bool {
	deadline := time.Now().Add(chromeStartBudget)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return false
		}
		if probeCDP(port) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(chromeProbePause):
		}
	}
	return false
}

func probeCDP(port int) bool {
	request, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/json/version", nil)
	if err != nil {
		return false
	}
	client := devtoolsHTTPClient()
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

// probeOpenPage verifies Chrome still has at least one open page target.
// On macOS, clicking a window's red close button leaves Chrome alive with zero tabs.
func probeOpenPage(port int) bool {
	request, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/json/list", nil)
	if err != nil {
		return false
	}
	client := devtoolsHTTPClient()
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil || len(raw) == 0 {
		return false
	}
	var targets []cdpTarget
	if json.Unmarshal(raw, &targets) != nil || len(targets) > cdpMaxListed {
		return false
	}
	_, ok := pickTarget(targets)
	return ok
}

func waitForCDPStop(ctx context.Context, port int) {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil || !probeCDP(port) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = listener.Close()
		return 0, errChromeLaunch
	}
	port := address.Port
	if err := listener.Close(); err != nil {
		return 0, err
	}
	return port, nil
}

func resolveChrome(goos string, env func(string) string, lookup func(string) (string, error), exists func(string) bool) (string, error) {
	if override := env(chromeEnvOverride); override != "" {
		if exists(override) {
			return override, nil
		}
		return "", errChromeMissing
	}
	for _, candidate := range chromeCandidates(goos, env) {
		if candidate.lookup {
			if path, err := lookup(candidate.path); err == nil && path != "" {
				return path, nil
			}
			continue
		}
		if exists(candidate.path) {
			return candidate.path, nil
		}
	}
	return "", errChromeMissing
}

func chromeCandidates(goos string, env func(string) string) []chromeCandidate {
	switch goos {
	case "darwin":
		return []chromeCandidate{{path: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}}
	case "windows":
		var candidates []chromeCandidate
		for _, base := range []string{env("ProgramFiles"), env("ProgramFiles(x86)")} {
			if base != "" {
				candidates = append(candidates, chromeCandidate{path: filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe")})
			}
		}
		if local := env("LOCALAPPDATA"); local != "" {
			candidates = append(candidates, chromeCandidate{path: filepath.Join(local, "Google", "Chrome", "Application", "chrome.exe")})
		}
		return candidates
	default:
		return []chromeCandidate{
			{path: "google-chrome", lookup: true},
			{path: "google-chrome-stable", lookup: true},
			{path: "chromium", lookup: true},
			{path: "chromium-browser", lookup: true},
		}
	}
}

func pathExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func writeJSONFile(path string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, append(encoded, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return err
		}
		return os.Rename(temporary, path)
	}
	return nil
}
