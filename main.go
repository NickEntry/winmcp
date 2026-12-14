// Command winmcp is a Windows desktop-control MCP server.
//
// It gives a model the screen as a PNG in its own context, the pointer and the
// keyboard as SendInput, and one thing it cannot do: clear the emergency stop.
// The stop is a RegisterHotKey binding, so nothing is hooked, injected or
// filtered, and the only ways out are a person pressing the resume chord or
// clicking the button in the control panel on their own machine.
//
// It speaks MCP over stdio. stdout carries the protocol and nothing else; every
// diagnostic goes to stderr or the log file, because one stray Println on stdout
// breaks the session.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/config"
	"winmcp/internal/keyspec"
	"winmcp/internal/manager"
	"winmcp/internal/mcpserver"
	"winmcp/internal/panel"
	"winmcp/internal/platform"
	"winmcp/internal/safety"
	"winmcp/internal/scriptlib"
	"winmcp/internal/tools"
)

// version and buildStamp are stamped at build time with
// -ldflags "-X main.version=... -X main.buildStamp=...".
//
// Every diagnostic this program prints carries the version, because the most
// expensive kind of bug report is one that turns out to be about a build the
// reporter is not running. A screenshot of the first line is then enough to tell
// which binary it was.
var (
	version    = "dev"
	buildStamp = "unset"
)

// shutdownSettle is set by run() once the tool server exists, so the exit paths in
// main can settle the machine even though os.Exit skips run()'s deferred calls.
//
// It is a package variable rather than a return value because the paths that need it
// are the ones that do not return: an error exit, a panic. A nil value means the
// server was never built, which is the only case where there is nothing to release.
var shutdownSettle = func(string) {}

func main() {
	// A panic in the main goroutine would close a double-clicked window with a Go
	// stack trace and nothing a person can act on. Catch it, print it, and hold the
	// window open. The stack is still shown, because hiding it would make a real
	// bug impossible to report.
	defer func() {
		if r := recover(); r != nil {
			// A panic can happen mid-action, with a key still down. Settle before the
			// window closes: the process is about to disappear and nobody will be
			// there to release it.
			shutdownSettle("panic")
			fmt.Fprintf(os.Stderr, "\nwinmcp %s (built %s) 崩了：%v\n\n%s\n", version, buildStamp, r, debug.Stack())
			if platform.Console() {
				platform.PauseForEnter("按回车键关闭这个窗口…")
			}
			os.Exit(2)
		}
	}()
	if err := run(); err != nil {
		// stderr, never stdout: stdout is the protocol.
		fmt.Fprintf(os.Stderr, "winmcp %s (built %s): %v\n", version, buildStamp, err)
		// A double-clicked window closes the instant the process exits, taking the
		// reason with it. When there is a console, hold it open for one keypress so
		// the message can actually be read.
		if platform.Console() {
			platform.PauseForEnter("\n按回车键关闭这个窗口…")
		}
		// os.Exit skips deferred functions, so the settle that run() arranged would
		// never happen here. This path is exactly where a failure is most likely to
		// have left something held.
		shutdownSettle("error exit")
		os.Exit(1)
	}
}

func run() error {
	var (
		configPath = flag.String("config", "", "config file (default: winmcp.json next to the executable)")
		noPanel    = flag.Bool("no-panel", false, "do not start the control panel")
		panelAddr  = flag.String("panel-listen", "", "override ui.listen, e.g. 127.0.0.1:8791")
		stopChord  = flag.String("stop-hotkey", "", "override stop_hotkey for this run only")
		resumeKey  = flag.String("resume-hotkey", "", "override resume_hotkey for this run only")
		logPath    = flag.String("log", "", "override log_file for this run only")
		printCaps  = flag.Bool("capabilities", false, "print the capability declaration as JSON and exit")
		showVer    = flag.Bool("version", false, "print the version and exit")
		forceStdio = flag.Bool("stdio", false, "serve MCP over stdin even when no client is piping into us")
		forceRes   = flag.Bool("resident", false, "run the control panel and hotkeys without an MCP client")
		newToken   = flag.Bool("new-token", false, "generate a fresh MCP token, save it and exit")
		elevate    = flag.Bool("elevate", false, "relaunch elevated (UAC) if not already an administrator, and exit this copy")
		noElevate  = flag.Bool("no-elevate", false, "never ask for elevation, even when input to elevated windows would be silently dropped")
	)
	flag.Parse()

	if *showVer {
		// One line, parseable, and on stderr like every other diagnostic.
		fmt.Fprintf(os.Stderr, "winmcp %s built %s\n", version, buildStamp)
		return nil
	}

	// ---- identity ----

	// Printed before anything can fail, so the first line of any output — including a
	// panic — says which build is running. stderr is the diagnostics channel; a
	// client sees it in its log and ignores it.
	if !*printCaps {
		fmt.Fprintf(os.Stderr, "winmcp %s (built %s)\n", version, buildStamp)
	}

	// ---- elevation ----

	// A lower-integrity process cannot click an elevated window: Windows accepts the input
	// and discards it, so a game with an anti-cheat driver gets screenshots that work and
	// clicks that do nothing. That is the most confusing failure this program has, and the
	// only fix is to be elevated.
	//
	// It is not automatic. A UAC prompt is a modal interruption, and an MCP client may
	// reconnect many times; prompting on every start would be unusable. So it happens when
	// asked for (--elevate), or once on a first run that looks like a person starting it,
	// and never when --no-elevate is given.
	if platform.NeedsElevationPrompt(*elevate, *noElevate, *printCaps || *showVer, version) {
		// Recorded before the prompt: a declined dialog and a crash mid-prompt both leave
		// the question answered, and re-asking on every start is what this avoids.
		if err := platform.MarkElevationAsked(version); err != nil {
			fmt.Fprintf(os.Stderr, "winmcp: could not record the elevation decision: %v\n", err)
		}
		if err := platform.RelaunchElevated(os.Args[1:]); err != nil {
			if errors.Is(err, platform.ErrElevationDeclined) {
				// Declining is an answer, not a bug. Say what it costs and carry on at the
				// current integrity level rather than refusing to start.
				fmt.Fprintln(os.Stderr, "winmcp: elevation declined; running unelevated. "+
					"Input sent to an elevated window will be silently discarded — screenshots still work.")
			} else {
				fmt.Fprintf(os.Stderr, "winmcp: could not relaunch elevated: %v\nrunning unelevated.\n", err)
			}
		} else {
			// The elevated copy is starting. This one must exit, or two servers will drive
			// the same pointer.
			return nil
		}
	}

	// ---- config ----

	path := *configPath
	if path == "" {
		p, err := config.DefaultPath()
		if err != nil {
			return err
		}
		path = p
	}
	file := &config.File{Path: path}
	cfg, err := file.Load()
	if err != nil {
		return fmt.Errorf("config %s: %w", path, err)
	}
	// A load that had to create the file returns a non-nil error explaining why it
	// could not; that is worth printing but not fatal, because the defaults work.
	if cfg == nil {
		return fmt.Errorf("config %s produced no settings", path)
	}

	// A network endpoint without a credential is the one configuration that must not
	// be reachable, so a missing token is generated rather than refused: on first run
	// there is no token to have typed, and asking a person to invent 32 random
	// characters is how they end up with "1234".
	if cfg.TokenWasGenerated() {
		if err := file.Save(cfg); err != nil {
			return fmt.Errorf("the MCP token could not be written to %s: %w. "+
				"The endpoint will not start without it; fix the file permissions or set mcp.enabled to false", path, err)
		}
		fmt.Fprintf(os.Stderr, "winmcp: 已生成 MCP 令牌并写入 %s\n", path)
	}

	if *newToken {
		tok, err := config.GenerateToken()
		if err != nil {
			return err
		}
		cfg.MCP.Token = tok
		if err := file.Save(cfg); err != nil {
			return err
		}
		// The token goes to stdout so it can be piped (`-new-token | clip`), which is
		// safe here because this mode exits before any protocol is served.
		fmt.Fprintf(os.Stdout, "%s\n", tok)
		return nil
	}

	// Command-line overrides apply to this run only and are not written back, so a
	// one-off experiment cannot silently become the saved configuration.
	overridden := false
	if *stopChord != "" {
		cfg.StopHotkey = *stopChord
		overridden = true
	}
	if *resumeKey != "" {
		cfg.ResumeHotkey = *resumeKey
		overridden = true
	}
	if *logPath != "" {
		cfg.LogFile = *logPath
	}
	if *noPanel {
		cfg.UI.Enabled = false
	}
	if *panelAddr != "" {
		cfg.UI.Listen = *panelAddr
		cfg.UI.Enabled = true
	}
	if overridden {
		if err := cfg.Validate(); err != nil {
			return fmt.Errorf("command-line overrides: %w", err)
		}
	}

	// ---- log ----

	logFile, logf, err := openLog(cfg.LogFile)
	if err != nil {
		return err
	}
	if logFile != nil {
		defer logFile.Close()
	}

	// ---- state, manager, hotkeys ----

	state := safety.New()
	mgr := manager.New(state, file, cfg)
	mgr.SetLogger(logf)

	// The desktop backend is built before anything else so that -capabilities is a
	// real smoke test: it resolves every Win32 export this build needs, and exits
	// non-zero naming the one that is missing. Asking it to declare capabilities on
	// a machine where the bindings are broken would be a lie.
	desktop, err := platform.New()
	if err != nil {
		return err
	}
	defer desktop.Close()

	if *printCaps {
		srv := tools.New(desktop, state)
		srv.Config = adaptSettings(mgr)
		_, out, err := srv.Capabilities(context.Background(), nil, tools.CapabilitiesIn{})
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, tools.JSON(out))
		return nil
	}

	// Bind the stop before serving anything. A tool that can move the pointer and
	// cannot be stopped is worse than one that will not start, so a taken chord is
	// fatal here rather than a warning.
	if err := mgr.Start(); err != nil {
		return err
	}
	defer mgr.Close()

	server := tools.New(desktop, state)
	server.Config = adaptSettings(mgr)
	// What update_check compares against. The same value that goes into the version
	// resource, so "what this build says about itself" has one answer.
	server.Version = version
	// The script library lives beside the config, not inside it: the config holds
	// settings and the library holds user data, and one file would make "reset my
	// settings" and "lose my scripts" the same action.
	if libPath := tools.ScriptLibraryPathFor(path); libPath != "" {
		server.Scripts = scriptlib.Open(libPath)
	}
	server.Logf = logf
	// A held key must not survive the stop, and must not survive shutdown either: the
	// process going away with W still down leaves the machine walking.
	server.WireStopReleasesKeys()

	// Shutdown has to settle the machine on every way out, not just the tidy one.
	//
	// A deferred call inside run() covers "run returned nil" and nothing else: os.Exit
	// skips every deferred function, and main's error paths call it. Ctrl+C and
	// SIGTERM do return from run(), but only after whatever is blocked on ctx notices
	// — and a process killed while a script holds W never gets there at all.
	//
	// So the settle runs from main, once, from three triggers, and is idempotent
	// because a person pressing Ctrl+C twice should not release things twice.
	var settleOnce sync.Once
	settle := func(why string) {
		settleOnce.Do(func() {
			if released := server.Settle(why); len(released) > 0 {
				logf("shutdown (%s) settled: %v", why, released)
			}
		})
	}
	shutdownSettle = settle
	defer settle("run returned")

	logf("started version=%s config=%s %s", version, path, mgr.String())

	// ---- the MCP server object, shared by stdio and HTTP ----

	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "winmcp",
		Version: version,
		Title:   "WinMCP — Windows desktop control with a human-only emergency stop",
	}, &mcp.ServerOptions{
		Instructions: instructions(mgr.Settings().StopHotkey, mgr.Settings().ResumeHotkey),
	})
	server.Register(srv)
	// Bracket every tool call with an input sample. Registered after the tools so it
	// wraps them all; it only reacts to tools/call.
	srv.AddReceivingMiddleware(server.InputWatchMiddleware())
	// The frame burst sits inside the input sampler: it starts before the action and stops
	// when the action returns, and the note about unexpected input still describes the
	// whole call.
	srv.AddReceivingMiddleware(server.FrameCaptureMiddleware())

	// ---- network MCP endpoint ----

	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	// update_apply starts the updater and then asks the process to leave, because the
	// updater cannot replace the image while it is running. Cancelling the root context
	// is the same path Ctrl+C takes: the protocol loop returns, main's settle releases
	// anything held, and the process exits.
	server.RequestShutdown = func(reason string) {
		logf("shutdown requested: %s", reason)
		stopSignals()
	}

	ep := &endpoint{}
	defer ep.close()

	if mcpCfg := mgr.Config().MCP; mcpCfg.Enabled {
		n, err := mcpserver.Start(ctx, srv, mcpserver.Options{
			Addr:  mcpCfg.Listen,
			Path:  mcpCfg.Path,
			Token: mcpCfg.Token,
			Logf:  logf,
		})
		if err != nil {
			return err
		}
		ep.set(n)
		logf("mcp endpoint listening on %s (token=%v)", n.Addr(), mcpCfg.Token != "")
	}

	// ---- panel ----

	// The panel lives behind a lock because followPanel replaces it when the listen
	// address changes, while this goroutine (and the banner) read it.
	pnl := &panelSlot{}
	if mgr.Settings().UIEnabled {
		p := panel.New(panelBackend{mgr: mgr, srv: server, ep: ep, logf: logf}, version)
		if err := p.Start(); err != nil {
			// A panel that cannot bind must not take the MCP session down with it:
			// the stop still works from the keyboard, which is the part that matters.
			fmt.Fprintf(os.Stderr, "winmcp %s (built %s): %v\n", version, buildStamp, err)
			logf("control panel not started: %v", err)
		} else {
			pnl.set(p)
		}
	}
	defer pnl.close()

	// ---- watch the config file ----

	watchStop := make(chan struct{})
	defer close(watchStop)
	go mgr.Watch(time.Second, watchStop)

	// The panel follows a listen-address change by restarting on the new address.
	// Everything else (chords, defaults) the manager applies itself.
	go followPanel(mgr, pnl, version, logf, server, ep, watchStop)
	go followMCP(ctx, mgr, ep, srv, logf, watchStop)

	go func() {
		<-ctx.Done()
		logf("shutting down")
	}()

	// ---- serve ----

	// ---- which mode? ----

	// A client starts this process with stdin as a pipe and speaks MCP over it. A
	// person double-clicking the exe gets a console instead, where the JSON-RPC
	// stream would be their keyboard — serving MCP there reads stdin once, gets
	// nothing usable and exits, which looks like "it wrote the config and died".
	//
	// So the console case becomes a resident mode: the control panel and the stop
	// hotkeys, no protocol. That is the only thing a person who launched it by hand
	// can act on anyway, and it gives the error messages somewhere to be read.
	if chooseMode(platform.Console(), *forceRes, *forceStdio) == modeResident {
		return serveResident(ctx, mgr, pnl, ep, logf)
	}

	if err := srv.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("serving MCP over stdio: %w", err)
	}
	return nil
}

// runMode is how this process decided to spend its life.
type runMode int

const (
	// modeStdio serves MCP over stdin, which is what a client expects.
	modeStdio runMode = iota
	// modeResident serves the panel and the hotkeys only, which is what a person
	// who launched the exe by hand can act on.
	modeResident
)

// chooseMode decides between the two, and is a pure function so the decision can
// be tested without a console.
//
// The default is stdio: a client is the normal case, and a client always pipes. The
// console case means nobody is talking the protocol, so serving it would read a
// person's keystrokes as JSON-RPC and exit at the first newline. -resident and
// -stdio are the explicit overrides; -stdio wins so a script can force the protocol
// even from a terminal.
func chooseMode(interactive, forceResident, forceStdio bool) runMode {
	if forceStdio {
		return modeStdio
	}
	if forceResident || interactive {
		return modeResident
	}
	return modeStdio
}

// residentInfo is what the banner needs, so the resident path can be tested without
// a live manager.
type residentInfo interface {
	Settings() manager.Settings
	Bindings() (string, string, error)
	ConfigPath() string
}

// serveResident is the mode for a person who launched the exe themselves: no MCP
// stream, the panel and the hotkeys, until Ctrl+C.
//
// It prints where the panel is and which chords are bound, because the window is
// the only place those can be read before a client is configured — and the chords
// are the thing a person needs to know if the AI ever goes wrong.
func serveResident(ctx context.Context, mgr residentInfo, pnl panelAddr, net mcpAddr, logf func(string, ...any)) error {
	sett := mgr.Settings()
	stop, resume, bindErr := mgr.Bindings()

	fmt.Fprintf(os.Stderr, "\nWinMCP %s\n", version)
	if pnl != nil && pnl.Addr() != "" {
		fmt.Fprintf(os.Stderr, "  控制面板   http://%s\n", pnl.Addr())
	} else {
		fmt.Fprintf(os.Stderr, "  控制面板   未启动（配置里 ui.enabled 为 false，或用 -no-panel 关掉了）\n")
	}
	fmt.Fprintf(os.Stderr, "  急停       %s\n", stop)
	fmt.Fprintf(os.Stderr, "  解除急停   %s\n", resume)
	if bindErr != nil {
		fmt.Fprintf(os.Stderr, "  热键绑定失败：%v\n", bindErr)
	}
	var urls []string
	if net != nil {
		urls = net.URLs()
	}
	if len(urls) > 0 {
		for i, u := range urls {
			if i == 0 {
				fmt.Fprintf(os.Stderr, "  MCP 地址   %s\n", u)
				continue
			}
			fmt.Fprintf(os.Stderr, "             %s\n", u)
		}
	} else {
		fmt.Fprintf(os.Stderr, "  MCP 地址   未启用（配置里 mcp.enabled 为 false）\n")
	}
	fmt.Fprintf(os.Stderr, "  配置文件   %s\n", mgr.ConfigPath())
	if sett.LogFile != "" {
		fmt.Fprintf(os.Stderr, "  日志       %s\n", sett.LogFile)
	}
	fmt.Fprint(os.Stderr, residentHint())
	fmt.Fprintf(os.Stderr, "\n")

	logf("resident mode: stop=%s resume=%s", stop, resume)

	// A resident process must not exit just because nothing is happening; it waits
	// for the signal. The config watcher and the panel keep running either way.
	<-ctx.Done()
	fmt.Fprintln(os.Stderr, "\n正在退出…")
	return nil
}

// residentHint is the closing note of the banner, kept as a function so a test can
// assert on the wording that matters: the window stays open on purpose.
func residentHint() string {
	return "\n这个窗口要留着，不是卡住了。给 AI 用，请在 MCP 客户端里配置本程序启动；" +
		"这边关掉，客户端就拉不起它了。\n按 Ctrl+C 退出。\n"
}

// panelAddr is what the banner needs from the panel.
type panelAddr interface {
	Addr() string
}

// mcpAddr is what the banner needs from the MCP endpoint.
type mcpAddr interface {
	URLs() []string
}

// openLog opens the action log. A nil file means no log file, which is the
// default: the log records where input went, and writing that to disk unasked
// would be a surprise.
func openLog(path string) (io.WriteCloser, func(string, ...any), error) {
	if path == "" {
		return nil, func(string, ...any) {}, nil
	}
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, nil, fmt.Errorf("creating the log directory %s: %w", dir, err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, nil, fmt.Errorf("opening the log file %s: %w", path, err)
	}
	var mu sync.Mutex
	logger := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
	}
	return f, logger, nil
}

// adaptSettings bridges the manager to the narrow interface the tool layer wants,
// so the tools do not import the config package and a test can hand them fixed
// values.
type settingsAdapter struct{ mgr *manager.Manager }

func adaptSettings(m *manager.Manager) tools.Settings { return settingsAdapter{mgr: m} }

func (a settingsAdapter) Values() tools.SettingsSnapshot {
	s := a.mgr.Settings()
	return tools.SettingsSnapshot{
		StopHotkey:   s.StopHotkey,
		ResumeHotkey: s.ResumeHotkey,
		Downscale:    s.Downscale,
		Backend:      s.Backend,
		MonitorIndex: s.MonitorIndex,
	}
}

func (a settingsAdapter) ReservedForSynthesis(c keyspec.Chord) (string, bool) {
	return a.mgr.ReservedForSynthesis(c)
}

func (a settingsAdapter) CurrentBindings() (string, string) {
	stop, resume, _ := a.mgr.Bindings()
	return stop, resume
}

// panelBackend adapts the manager and the tool server to the panel.
type panelBackend struct {
	mgr  *manager.Manager
	srv  *tools.Server
	ep   *endpoint
	logf func(string, ...any)
}

// endpoint holds the live network listener behind a lock.
//
// A plain pointer would be captured by `defer x.Close()` at the moment the defer is
// evaluated, so a listener replaced on a config change would leak while the old one
// was closed twice. It also lets the panel read the current listener from another
// goroutine without racing the one that replaces it.
type endpoint struct {
	mu  sync.Mutex
	srv *mcpserver.Server
}

func (e *endpoint) set(s *mcpserver.Server) {
	e.mu.Lock()
	old := e.srv
	e.srv = s
	e.mu.Unlock()
	if old != nil && old != s {
		old.Close()
	}
}

func (e *endpoint) get() *mcpserver.Server {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.srv
}

func (e *endpoint) close() {
	e.mu.Lock()
	s := e.srv
	e.srv = nil
	e.mu.Unlock()
	if s != nil {
		s.Close()
	}
}

// URLs reports the addresses a client can dial, for the startup banner.
func (e *endpoint) URLs() []string {
	if s := e.get(); s != nil {
		return s.URLs()
	}
	return nil
}

func (p panelBackend) State() *safety.State { return p.mgr.State() }

func (p panelBackend) Config() *config.Config { return p.mgr.Config() }

// ScreenshotPNG runs the screenshot tool and hands back the image bytes, so the
// panel preview shows exactly what a tool call would return.
func (p panelBackend) ScreenshotPNG(ctx context.Context) ([]byte, error) {
	res, _, err := p.srv.Screenshot(ctx, nil, tools.ScreenshotIn{})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, fmt.Errorf("screenshot returned nothing")
	}
	for _, c := range res.Content {
		if img, ok := c.(*mcp.ImageContent); ok {
			return img.Data, nil
		}
	}
	return nil, fmt.Errorf("screenshot returned no image block")
}

// MCP reports what the endpoint is actually doing, which is not always what the
// config asked for: a rebind can fail, and then the page must show the truth.
func (p panelBackend) MCP() panel.MCPState {
	n := p.ep.get()
	if n == nil {
		return panel.MCPState{Running: false}
	}
	return panel.MCPState{
		Running: true,
		Bound:   n.Addr(),
		URLs:    n.URLs(),
		LAN:     n.LANReachable(),
	}
}

func (p panelBackend) Bindings() (string, string, error) { return p.mgr.Bindings() }

func (p panelBackend) Save(cfg *config.Config) error { return p.mgr.Save(cfg) }

func (p panelBackend) Capabilities() any {
	_, out, err := p.srv.Capabilities(context.Background(), nil, tools.CapabilitiesIn{})
	if err != nil {
		return nil
	}
	return out
}

func (p panelBackend) Logf(format string, args ...any) { p.logf(format, args...) }

// panelSlot holds the live panel behind a lock. followPanel replaces the server when
// the listen address changes, while the main goroutine and the banner read it; a bare
// pointer shared between the two is a data race and the replaced server was never
// closed by anything.
type panelSlot struct {
	mu  sync.Mutex
	srv *panel.Server
}

func (p *panelSlot) get() *panel.Server {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.srv
}

// set installs a new panel (or nil), closing the one it replaces.
func (p *panelSlot) set(s *panel.Server) {
	p.mu.Lock()
	old := p.srv
	p.srv = s
	p.mu.Unlock()
	if old != nil && old != s {
		old.Close()
	}
}

func (p *panelSlot) close() { p.set(nil) }

// Addr reports the address the live panel is listening on, or "" when there is none.
// It is what the banner and the resident mode read.
func (p *panelSlot) Addr() string {
	if s := p.get(); s != nil {
		return s.Addr()
	}
	return ""
}

// followPanel restarts the control panel when its listen address changes, and
// starts or stops it when ui.enabled is flipped.
//
// The address is the one setting the manager cannot apply in place: an http.Server
// cannot move to a new listener, so the old one is shut down and a new one opened.
func followPanel(mgr *manager.Manager, pnl *panelSlot, version string, logf func(string, ...any), srvForPanel *tools.Server, ep *endpoint, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-mgr.Changed():
		}
		sett := mgr.Settings()
		current := ""
		if cur := pnl.get(); cur != nil {
			current = cur.Addr()
		}
		want := ""
		if sett.UIEnabled {
			want = sett.UIListen
		}
		if want == "" {
			if pnl.get() != nil {
				pnl.set(nil)
				logf("control panel stopped")
			}
			continue
		}
		if current != "" && sameListen(current, want) {
			continue
		}
		pnl.set(nil)
		p := panel.New(panelBackend{mgr: mgr, srv: srvForPanel, ep: ep, logf: logf}, version)
		if err := p.Start(); err != nil {
			logf("control panel could not restart on %s: %v", want, err)
			continue
		}
		pnl.set(p)
		logf("control panel moved to %s", p.Addr())
	}
}

// followMCP restarts the network endpoint when its address, path or token changes.
//
// The token has to be part of this: a rotated token that the running listener does
// not know about would leave the old credential working, which is the exact
// situation rotation exists to end. Restarting drops live sessions — that is the
// intended effect of revoking a credential.
func followMCP(ctx context.Context, mgr *manager.Manager, ep *endpoint, srv *mcp.Server, logf func(string, ...any), stop <-chan struct{}) {
	applied := mgr.Config().MCP
	for {
		select {
		case <-stop:
			return
		case <-ctx.Done():
			return
		case <-mgr.Changed():
		}
		want := mgr.Config().MCP
		if want.Listen == applied.Listen && want.Path == applied.Path && want.Token == applied.Token && want.Enabled == applied.Enabled {
			continue
		}
		applied = want

		ep.close()
		if !want.Enabled {
			logf("mcp endpoint stopped (mcp.enabled is false)")
			continue
		}
		n, err := mcpserver.Start(ctx, srv, mcpserver.Options{
			Addr:  want.Listen,
			Path:  want.Path,
			Token: want.Token,
			Logf:  logf,
		})
		if err != nil {
			// The old listener is already closed, so the honest state is "no endpoint"
			// plus the reason. The panel still shows the address, so a person can see
			// the mismatch and fix it.
			logf("mcp endpoint could not restart on %s: %v", want.Listen, err)
			fmt.Fprintf(os.Stderr, "winmcp %s (built %s): %v\n", version, buildStamp, err)
			continue
		}
		ep.set(n)
		logf("mcp endpoint moved to %s", n.Addr())
	}
}

// sameListen compares a bound address with a requested one, treating a ":0"
// request as satisfied by whatever port was actually chosen.
func sameListen(bound, want string) bool {
	if bound == want {
		return true
	}
	return strings.HasSuffix(want, ":0") && strings.HasPrefix(bound, strings.TrimSuffix(want, ":0"))
}

// instructions is the server-level note a client shows the model once, before it
// calls anything.
func instructions(stop, resume string) string {
	return strings.TrimSpace(fmt.Sprintf(`
This server controls a real Windows desktop. Screenshots come back as images in your
context; the coordinates on those images are what the mouse tools expect, so pass them
back unchanged.

Emergency stop: a person at the keyboard can press %s at any moment, or click Stop in
the control panel on their machine. While it is engaged, every tool that moves the
pointer or types returns an emergency_stopped error and does nothing. Screenshots and
status still work, so you can see where things stopped. You cannot clear it:
emergency_resume exists only to say so, and press_key refuses to synthesise either
emergency chord because the system would deliver it as a real keypress. Only a person
pressing %s, or clicking Resume, clears it. Do not try to work around it; if you see
emergency_stopped, stop and tell the person what you were doing and why.

Call capabilities before relying on a capture backend, and screenshot before using
model coordinates for the first time.
`, stop, resume))
}
