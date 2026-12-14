// Package tools implements the MCP tool surface.
//
// Two rules run through every file here:
//
//  1. A write tool asks [safety.State.BeforeWrite] first and does nothing if the
//     stop is engaged. Read-only tools do not, so a person can still see where
//     the AI got to.
//  2. The only resume path is a hotkey. The tool that looks like it resumes
//     reports why it will not.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/png"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/coord"
	"winmcp/internal/keyboard"
	"winmcp/internal/keyspec"
	"winmcp/internal/platform"
	"winmcp/internal/safety"
	"winmcp/internal/scriptlib"
	"winmcp/internal/watch"
)

// Defaults for the screenshot tool. 1280 is where vision models are accurate:
// above it the token cost grows faster than the accuracy, below it small UI text
// stops being legible.
const (
	DefaultMaxEdge = 1280
	// MaxTextChunk is how many characters are typed before the stop is checked
	// again. The plan asks for "the next SendInput call" as the interruption
	// granularity, so a long string is split rather than sent as one call.
	MaxTextChunk = 64
)

// Settings is what the tool layer needs from the live configuration. It is an
// interface rather than a struct so the tools do not depend on the config package
// and a test can hand them fixed values.
type Settings interface {
	// Values returns the current settings snapshot.
	Values() SettingsSnapshot
	// ReservedForSynthesis reports whether a chord is an emergency chord that a
	// tool must not synthesise, and which one.
	ReservedForSynthesis(c keyspec.Chord) (role string, reserved bool)
	// CurrentBindings returns the chords actually registered, for reporting.
	CurrentBindings() (stop, resume string)
}

// SettingsSnapshot mirrors manager.Settings without importing it.
type SettingsSnapshot struct {
	StopHotkey   string
	ResumeHotkey string
	Downscale    int
	// Scale is the configured fraction; empty means use Downscale.
	Scale        string
	Backend      string
	MonitorIndex int
}

// Server is the tool surface: the platform backend, the stop state, and the
// action log.
type Server struct {
	Desktop platform.Desktop
	State   *safety.State
	// Config is the live settings. It may be nil, in which case the compiled-in
	// defaults are used.
	Config Settings

	// Logf receives one line per action. It is never given typed text.
	Logf func(format string, args ...any)

	// held tracks keys currently down; heldOnce keeps it constructible on demand.
	held     *keyboard.Registry
	heldOnce sync.Once
	// buttons tracks mouse buttons down, for the same reason and with the same stop hook.
	buttons *heldButtons
	btnOnce sync.Once

	// script / lastScript are the running job and the most recent finished one. Only one
	// script may run at a time: two scripts driving one pointer is a race, not
	// concurrency.
	// altTab remembers whether this server is the one holding Alt for the switcher.
	altTab altTabState

	scriptMu sync.Mutex
	script   *job
	// history keeps the most recent finished jobs, so "how did that one end" is still
	// answerable after the next script has run. Bounded: a long session should not grow
	// an unbounded list of completed work.
	history []*job

	mu sync.Mutex
	// plans caches the last plan per monitor so a mouse call can be given model
	// coordinates even if the caller lost the screenshot metadata.
	plans map[int]coord.Plan
	// windowPlans holds window captures, keyed by the window's class name. They are kept
	// apart from the display plans because the two describe pictures with different
	// origins, and mixing them shifts every click.
	windowPlans map[string]coord.Plan
	last        coord.Plan
	have        bool

	// Version is what this build reports, used by update_check to compare against the
	// published release. Empty means the caller did not set it, and the check says so
	// rather than comparing against "dev".
	Version string

	// RequestShutdown asks the process to exit cleanly. update_apply sets it: the
	// updater cannot replace a locked image until this process is gone, so the tool
	// that starts the updater has to be the one that ends the server. Nil means the
	// process has no clean way out, and update_apply says so rather than pretending.
	RequestShutdown func(reason string)

	// Scripts is the saved-script library. Nil means the feature is off, which is what a
	// build without a config path looks like.
	Scripts *scriptlib.Store

	// Watch detects input this program did not send, so a model can tell "the tool
	// is broken" from "somebody moved the mouse". It is bracketed around each tool
	// call; there is no timer and no hook. See internal/watch.
	Watch *watch.Watcher
	// LastReport is the most recent drain, for the unexpected_inputs tool.
	LastReport watch.Report
}

// New builds a server.
func New(d platform.Desktop, st *safety.State) *Server {
	return &Server{
		Desktop:     d,
		State:       st,
		Logf:        func(string, ...any) {},
		plans:       map[int]coord.Plan{},
		windowPlans: map[string]coord.Plan{},
		Watch:       watch.New(),
	}
}

// settings returns the current snapshot, or the compiled-in defaults.
func (s *Server) settings() SettingsSnapshot {
	if s.Config == nil {
		return SettingsSnapshot{
			StopHotkey:   "Ctrl+Alt+Pause",
			ResumeHotkey: "Ctrl+Alt+Home",
			Downscale:    DefaultMaxEdge,
			Backend:      "auto",
			MonitorIndex: -1,
		}
	}
	return s.Config.Values()
}

// defaultStopChord and defaultResumeChord mirror the compiled-in defaults. They
// are duplicated here as parsed chords rather than read from the config package so
// the refusal still holds when no config is wired in — a mis-built main must fail
// closed, not open.
var (
	defaultStopChord   = mustParse("ctrl+alt+pause")
	defaultResumeChord = mustParse("ctrl+alt+home")
)

func mustParse(s string) keyspec.Chord {
	c, err := keyspec.Parse(s)
	if err != nil {
		panic("tools: built-in chord " + s + " does not parse: " + err.Error())
	}
	return c
}

// isReserved reports whether a chord is an emergency chord that must not be
// synthesised, using the live settings when there are any and the built-in
// defaults otherwise.
func (s *Server) isReserved(c keyspec.Chord) (string, bool) {
	if s.Config != nil {
		return s.Config.ReservedForSynthesis(c)
	}
	if c.VK == defaultStopChord.VK && c.Mods == defaultStopChord.Mods {
		return "stop", true
	}
	if c.VK == defaultResumeChord.VK && c.Mods == defaultResumeChord.Mods {
		return "resume", true
	}
	return "", false
}

// bindings reports the chords to name in a refusal or a status block.
func (s *Server) bindings() (stop, resume string) {
	if s.Config == nil {
		return "Ctrl+Alt+Pause", "Ctrl+Alt+Home"
	}
	return s.Config.CurrentBindings()
}

// Register adds every tool to the MCP server.
//
// The descriptions are long on purpose and are written in Chinese because the person
// operating this reads them. Each one answers four questions a model actually needs
// before calling — what it does, which parameters exist and what they change, what
// comes back, and what has already gone wrong for someone else — because every one of
// these cost a debugging session to learn.
func (s *Server) Register(srv *mcp.Server) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:  "screenshot",
		Title: "截图",
		Description: `截一块屏，返回 PNG 图像块 + 一行文字摘要。

参数（全部可选）：
- monitor_index：显示器序号，先调 list_monitors 看；省略=主屏。
- downscale：返回图的最长边像素，默认 1280，0=原生分辨率。视觉模型在 1280 附近最准也最省。
- backend："auto"（默认）| "dxgi" | "gdi"。auto 先试 DXGI，拿到空帧自动改用 GDI。
- cursor_mark：**默认 true**，在指针位置画一个十字标记，并在右下角贴一块放大图。走的是「单独读光标坐标 + 在图上画」，**不会把后端切成 gdi**，所以全屏游戏仍然用 dxgi 抓。要干净的原图就传 false。
- cursor_zoom：放大图的半径，单位是**原图像素**（缩放之前）。默认 75。0 关掉放大图。
- cursor_zoom_scale：放大倍数，默认 2。小按钮、小字用 3~4。
- show_cursor：把真正的光标位图画进图里。**这个会强制走 gdi**，全屏游戏可能因此抓不到画面——能用 cursor_mark 就别用它。
- grid：叠加带数字的坐标网格。准备点击时强烈建议打开，线旁的数字就是像素坐标。

返回：
1. 一个 image/png 内容块。
2. 一行文字摘要：本图 WxH（坐标系就是它）· 屏幕 WxH 物理像素 · scale · 后端 · 显示器。
3. 光标信息：screen_x/y（物理像素，给 coord_space="screen" 用）与 model_x/y（本图坐标，默认就是它），外加 visible / suppressed / captured_hint 三个判断。
3. 可能还有一行后端说明，或一条 WARNING（说明这一帧可能没有内容）。

**三种可选的图，按需要挑**：
- scale：分辨率比例，"1"、"3/4"、"1/2"（默认）、"1/4"。**1/2 是精确的**——一个模型像素正好覆盖 2×2 屏幕像素，坐标不会因取整而偏。日常用 1/2；要读小字用 1。
- tile：把图切成每块长边 ≤1800 的几块，避免客户端再压一次。**只在需要读细节时用**，每块都是一张图，都要算 token。1920 的屏幕本来就在客户端限制以内，切了没意义。
- frame：把图放进一个带标尺、光标引导线和状态栏的边框里。**图内一个像素都不画**，所有信息都在外面。要坐标又不想遮挡画面时用它。frame 和 tile、grid 不能同时开。

必读的坑：
- 图上的像素坐标就是鼠标工具要的坐标，原样传回去，不要自己换算。
- 你的客户端很可能把这张图缩放了再给你看。你按看到的样子估出来的坐标，属于那个显示尺寸，不是图像真实像素——这是这类工具最常见的错点，会让点击整体偏移。要确凿数字就用 grid=true。
- 客户端也可能压缩分辨率。以上面摘要里的「本图 WxH」为准，那是唯一的权威尺寸。
- 如果你有办法用程序量像素（写脚本、调工具、查 DOM），就不要靠眼睛估坐标。缩放渲染下视觉估计会系统性偏移，而且看起来完全合理——这是这类操作最容易出、也最难发现的一种错。
- 整帧一个颜色 = 抓取没抓到内容（某些全屏独占、UAC 安全桌面、锁屏）。别照它点。
- 全屏游戏 DXGI 会返回纯黑，auto 会自动回退 GDI，摘要里会写明 fell back to gdi。
- 急停进行中仍然可用（只读）。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.Screenshot)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "list_monitors",
		Title: "显示器列表",
		Description: `列出所有显示器：序号、位置、物理像素尺寸、DPI 缩放、工作区。

参数：无。

返回：{count, monitors[]}，每项含 index、name、x、y、pixel_width、pixel_height、dpi、scale、primary、work_*。

用途：多屏时先调它，确认要截哪一块，把 index 传给 screenshot 的 monitor_index。
注意：pixel_width/pixel_height 是物理像素，截图不缩放时的尺寸就是它。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.ListMonitors)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "list_windows",
		Title: "窗口列表",
		Description: `列出可以单独截图的顶层窗口。

参数（全部可选）：
- title：只保留标题包含这段文字的窗口，不区分大小写。
- app：只保留可执行文件名包含这段文字的窗口，例如 "msedge"。
- include_hidden：连最小化和 DWM 隐藏的窗口一起列。

返回：{windows[], count, note?}。每项含 id、title、class_name、app_name、pid、x/y/w/h（窗口在屏幕上的位置和大小，物理像素）、active、minimized、cloaked。

用途：先列出窗口拿到 id，再调 screenshot_window 只截那一个。比截全屏再自己裁更省事，也不会因为别的窗口盖上来而变样。

必读的坑：
- **id 是窗口句柄，只在窗口活着的时候有效。** 存下来过一会儿再用会失败，那时重新列一次。
- minimized 的窗口没有像素可截，会报错，先恢复它。
- cloaked 的窗口（后台 UWP 应用、另一个虚拟桌面上的窗口）通常截出来是空白——它被列出来是为了让你知道有这个东西，不是为了让你截它。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.ListWindows)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "screenshot_window",
		Title: "截取窗口",
		Description: `只截一个窗口，不含屏幕上的其他东西。

参数：
- id（必填）：list_windows 给出的窗口 id。
- downscale（可选）：返回图的最长边像素；省略用配置里的默认值，0 表示原始大小。

返回：一个 image/png 内容块 + 一行摘要（窗口名、本图尺寸、窗口在屏幕的起点、scale、后端），以及结构化字段 window/window_id/image_width/screen_x/screen_y/backend/note。

**坐标怎么用**：图上的 (x, y) 加上窗口原点就是屏幕像素。摘要里会直接写出这个加法，例如「屏幕 = (100 + x, 50 + y)」。用 mouse_click 时传 coord_space="screen" 就是屏幕像素。

**它做了什么（和 screenshot 的区别）**：
- 屏幕截图读的是显示表面，目标程序完全不知情。
- 窗口截图调的是 PrintWindow(PW_RENDERFULLCONTENT)，请求由 DWM 合成层响应——所以被遮挡、部分移出屏幕的窗口也能截到完整内容。**目标程序不参与这次绘制**，它不会被惊动。
- 代价是多两处对反作弊可见的调用：PrintWindow 本身，以及枚举窗口时对目标进程的一次 OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION)（只为读 exe 路径）。两者都是微软文档化的只读接口，系统自己的截图工具也在用。
- 所以：**别拿它做高频轮询**。单次调用和系统截图工具无异，每帧一次会被当成录屏行为。要连续观察用 screenshot。

必读的坑：
- **独占全屏（exclusive fullscreen）的应用截不到。** 独占全屏的 swapchain 不在 DWM 合成路径里，截出来是纯色。
- **但窗口化/无边框的游戏是可以截到的**，实测原神在无边框模式下窗口截图能拿到完整画面。无边框是常见设置，所以别一看到是游戏就放弃这个工具。
- 纯色结果会带 WARNING，那时才改用 screenshot 截显示器。
- 拿不准用哪个时：日常看画面用 screenshot，它更快、更隐形；需要目标被遮挡、或者要精确到单个窗口时才用这个。
- 被别的窗口盖住不影响——这正是不用截全屏的理由。
- 窗口部分移出屏幕也能截到完整窗口，这是窗口截图相对屏幕截图的另一个好处。
- 纯色结果会带 WARNING，别照着它点。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.ScreenshotWindow)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "get_cursor",
		Title: "读光标位置",
		Description: `读指针当前位置，同时给物理像素和上一张截图的坐标。

参数：无。

返回：x、y（物理像素）；有截图时还带 model_x、model_y（同上一点在截图像素里的位置）。

用途：验证上一次 mouse_move 到底落在哪；或者拿当前指针位置换算成截图坐标再算偏移。

返回里还有三个判断，说的是指针被谁管着：
- **clipped（事实）**：指针被限制在比整个桌面更小的区域里。这是 GetClipCursor 的记录——程序夺走指针时会调 ClipCursor，系统记下来。区域只有几个像素宽就是钉死了。
- **centred_hint（提示）**：指针正好在某块屏幕的中心像素上。**单独看这个意义不大**，人手停在中间长得一模一样。
- **visible / suppressed**：系统报告光标是否显示、是否被系统抑制。

这两个要分开看，因为它们回答不同的问题：
- 原神这类把指针钉在中心的：clipped 是，centred 也是。
- 无限暖暖这类指针自由移动、靠 Raw Input 读增量的：clipped 不是，centred 也不是——但边缘拖动照样有效。
- 桌面上手停在中间：clipped 不是，centred 是。

所以「有没有被捕获」不要只看位置，先看 clipped。

必读的坑：
- 这是「系统认为」的指针。全屏游戏用 Raw Input 自己处理指针时，画面上的箭头可能和这个值对不上。
- 想确认画面上指针在哪儿，用 screenshot(show_cursor=true)，不要只看这个数。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.GetCursor)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "mouse_move",
		Title: "移动鼠标",
		Description: `把指针移到一点。可选地走得像人：带弧线、缓入缓出、带一点抖动。

参数：
- x、y（必填）：坐标。
- coord_space（可选）："model"（默认）= 上一张截图的像素坐标；"screen" = 物理屏幕像素。
- monitor_index（可选）：按哪块屏的截图坐标系算；省略=最后一张截图那块。
- jitter（可选）：路径上的横向抖动幅度，单位像素。**建议 2~3**——足以让轨迹不是一条直线。0 是平滑直连。
- duration_ms（可选）：整段移动摊到这么多毫秒。**建议 250~450**——人不会瞬移。急停能在中途打断。
- steps（可选）：路径点数；不给就按 60Hz 一帧一个点推。
- landing_jitter（可选）：**终点扰动半径，默认 3 像素**。人手点东西本来就落不到同一个像素上，这个散布正是「不像机器」的来源。传 0 表示要求精确落到那个像素。

返回：screen_x、screen_y、target、landing_error_px（**实测的落点误差**）、humanized。

**落点契约**：默认允许落在目标 3 像素半径内，超出 3 像素算没打中——但实际只会落在半径内，因为终点是先生成再瞄准的。误差会读回光标实测并放在 landing_error_px 里，不是估的。
要精确落点就传 landing_jitter=0；点小按钮、对像素级位置敏感时这么做。

必读的坑：
- 还没截过图就用 model 坐标会报错——先 screenshot，或者直接给 coord_space="screen"。
- 服务端没有以管理员运行、而目标窗口是提权进程时，Windows 会静默丢弃注入的输入：工具报成功，指针却纹丝不动。先看 capabilities.input.elevation。
- 指针不动还有另一种可能：全屏游戏接管了鼠标，系统光标被钉住。那种场合该用 mouse_move_relative。
- **锁定指针的 3D 游戏不要用这个工具**——它没有可移动的光标，转视角用 mouse_move_relative。
- 急停进行中被拒绝；有 duration_ms 时每一步之间都会重查。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)},
	}, s.MouseMove)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "mouse_click",
		Title: "点击鼠标",
		Description: `点击。**两种用法，取决于有没有光标**。

参数：
- x、y（可选，要么都给，要么都不给）：
  - **给了**：移到那个点再点。桌面上用这个。
  - **都不给**：在指针当前位置点击，不移动。**锁定指针的 3D 游戏用这个**——它把光标藏起来了，没有坐标可点。
- button（可选）："left"（默认）| "right" | "middle"。
- clicks（可选）：1（默认）| 2 | 3。
- hold_ms（可选）：按下后保持多少毫秒再松。**游戏漏点的时候用 30~80**——游戏按帧轮询输入，同一瞬间的 down+up 可能正好落在两帧之间，根本没被看见。
- jitter（可选）：接近目标时的横向抖动，**建议 2~3**。只影响走过去的样子，点击本身仍然精确落在目标上。
- duration_ms（可选）：走过去用多少毫秒，**建议 250~450**。
- coord_space（可选）："model"（默认）| "screen"。
- monitor_index（可选）。

返回：screen_x、screen_y、button、clicks、target。

必读的坑：
1. **锁定指针的游戏**（原神、绝大多数 3D 游戏）：不要传坐标。它读的是相对位移，绝对定位要么无效、要么把视角拖走。用不带 x/y 的原地点击，转视角用 mouse_move_relative。
2. 坐标估错。图被客户端缩放过，凭眼睛估的坐标会整体偏移。要真数字用 screenshot(grid=true)。
3. 服务端未提权而目标是提权窗口 → 输入被静默丢弃，工具报成功但什么也没发生。看 capabilities.input.elevation。
4. 急停进行中被拒绝。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.MouseClick)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "mouse_move_relative",
		Title: "相对移动（转视角）",
		Description: `按位移移动指针。**3D 游戏转视角只能用这个**——它读的是「鼠标移了多少」，不是「光标在哪」。

参数（两种写法，二选一）：
- dx、dy：水平/垂直位移，正数分别向右、向下。
- 或者 direction + distance：direction 取 right / left / up / down / up-left / up-right / down-left / down-right 之一，distance 是像素数。**方向和 dx/dy 不能同时给**——哪个优先不该由工具来猜。
- duration_ms（可选）：把整段位移摊到这么多毫秒里，而不是一瞬间完成。**这就是速度旋钮**：200~600 是平滑转视角，游戏会把它读成持续转动而不是一次跳变。急停能在中途打断。
- steps（可选）：拆成几次事件。给了 duration_ms 时由它自己定节拍，这个参数被忽略。
- pixels_per_degree（可选）：这台机器 + 这个游戏里「一度视角等于多少像素」。给了它就会额外回报转了多少度。**没有通用值**：鼠标 DPI、系统指针加速、游戏内灵敏度三者相乘，必须实测——转一次已知 90 度量出来。

返回：dx、dy、steps、duration_ms、degrees（给了 pixels_per_degree 才有）。

为什么必须存在：锁定指针的游戏把光标藏起来了，绝对坐标对它没有意义，只有相对位移能驱动视角。

必读的坑：
- 位移受系统指针加速影响，同样的 dx 在不同机器上转的角度不同。不确定就先用小值试，再按 pixels_per_degree 换算。
- 幅度上限 ±4000，超过会被拒绝——那已经是甩视角而不是微调了。
- 不给 duration_ms 时，一次事件塞几百像素，有的游戏只取最后一帧的量，看起来就是「转了一点点」。这时候给 duration_ms。
- **转过去必须能转回来**：+N 之后紧接 −N，画面应当回到原处。回不去就别再加大幅度——先按小值确认方向对，再逐步加。
- 游戏**还没捕获指针**时（登录界面、菜单、还没点进世界），相对位移只会移动系统光标，视角不动。用 get_cursor 看指针是不是被钉在屏幕中心来判断捕获没捕获。
- 急停进行中被拒绝；有 duration_ms 时，每一步之间都会重查。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)},
	}, s.MouseMoveRelative)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "mouse_down",
		Title: "按住鼠标键",
		Description: `按住一个鼠标键不放，不移动指针。

参数：
- button（可选）："left"（默认）| "right" | "middle"。

返回：button、already_down、held_now。

用途：需要持续按住的场合——弓箭蓄力、持续攻击、拖选、按住右键看周围。

必读的坑：
- 按住的按钮是服务端的状态。**急停触发时会自动全部松开**，不会出现「按了急停但左键还按着、角色一直在攻击」。
- 进程退出也会松开；被强杀则可能留在按下状态，用 mouse_up 收尾。
- 急停进行中被拒绝。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.MouseDown)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "mouse_up",
		Title: "松开鼠标键",
		Description: `松开一个鼠标键。

参数：
- button（可选）：要松开的键，默认 left。

返回：button、was_down、held_now。

说明：**急停期间也允许调用**。松手是安全方向，拦住它等于让按钮卡在按下状态。
如果 was_down=false，说明服务端没记录它按着（可能进程重启过），但仍然会发送松开事件——宁可多松一次。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)},
	}, s.MouseUp)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "mouse_drag",
		Title: "拖拽",
		Description: `在一点按下，分步移到另一点，松开。

**两种写法，二选一**：
- **绝对**：from_x、from_y、to_x、to_y。从一点拖到另一点。桌面上用这个。
- **相对**：dx、dy。从指针当前位置拖一个位移。**捕获了指针的程序（3D 游戏）只能用这个**——它忽略绝对定位。

参数：
- from_x、from_y、to_x、to_y（绝对写法）：起止坐标，规则同 mouse_move。
- dx、dy（相对写法）：拖动的像素位移。
- button（可选）："left"（默认）| "right" | "middle"。
- coord_space（可选）："model"（默认）| "screen"。只对绝对写法有意义。
- monitor_index（可选）。

返回：from_screen_x/y、to_screen_x/y、button、target。

说明：中间是分步移动的，不能省。一步跳到终点在很多程序里会被当成「点一下 + 一个游离的松开」，不是拖拽。

**按住什么（相对写法才有）**：
- hold：{button: "right"} 或 {keys: "ctrl"}。**默认按住左键**。
- 为什么要能换：拖动是一种手势形状，不是鼠标动作。原神千星编辑器里，按住右键滑是转视角，按住中键滑是平移；有的程序要按住某个键盘键再滑。所以按键是可选的，不是写死左键。
- button 是老写法的简写，等价于 hold={button:...}。两个一起给会被拒绝——它们是同一个问题的两个答案。

必读的坑：
- **绝对写法在锁定指针的 3D 游戏里什么都不做。** 它先用绝对坐标定位到起点，而捕获了指针的程序忽略绝对定位；按下和抬起照发，于是整个拖拽退化成「在指针当前位置点一下」。
  现在这种情况会**报错**而不是静默成功，报错里会说改用相对写法。以前它是不报错的，因为看不出来。
- **相对写法会真的移动指针**，从当前位置开始。所以调用前先确认指针在哪（get_cursor），不然拖的方向可能和你以为的不一样。
- 相对写法下返回的 from 和 to 坐标可能**完全相同**，那不是失败：指针被钉住时它本来就不动，位移被程序读走了。看画面有没有变化，不要看这两个数。
- 滑到屏幕边缘继续拖：读 Raw Input 的程序（原神、无限暖暖这类）照样有效，因为它们读的是设备增量，不是指针坐标。没有做「回中」处理，实测不需要。
- 验证它到底有没有动，看 get_cursor：拖完指针应当停在 to 附近。停在原地就是被忽略了。
- 起点落在文字上会选中一片文字，而不是拖拽。拖滚动条、拖窗口标题栏这类目标要先用 screenshot(grid=true) 确认坐标。
- 服务端未提权而目标是提权窗口 → 静默丢弃，同 mouse_click。
- 急停进行中被拒绝。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.MouseDrag)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "mouse_scroll",
		Title: "滚轮",
		Description: `移到一点并滚轮。

参数：
- x、y（必填）：坐标，规则同 mouse_move。
- delta（必填）：格数。正数向上（远离你），负数向下。±1..±20 是有用范围，0 会被拒绝。
- coord_space（可选）、monitor_index（可选）。

返回：screen_x、screen_y、delta、target。

坑：同 mouse_click 的前三条；另外滚轮在部分全屏游戏里被忽略。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)},
	}, s.MouseScroll)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "type_text",
		Title: "输入文本",
		Description: `把一段字符串当 Unicode 字符打进当前有焦点的窗口。

参数：
- text（必填）：要打的字符串。任意文字都行，中文、emoji 都可以，不依赖键盘布局。

返回：chars（字符数）、chunks（分块数）、target（前台窗口）。

说明：
- 用的是 KEYEVENTF_UNICODE，直接送字符本身，不走键盘布局，所以换输入法也不影响。
- 长文本按 64 字符分块发送，每块前重查一次急停，所以急停能打断长输入。
- 不会记录你打了什么，日志里只有长度。

必读的坑：
- 先确认焦点在正确的输入框上（先用 mouse_click 点一下），否则文字会打进别处。
- 服务端未提权而目标是提权窗口 → 静默丢弃，同 mouse_click。
- 急停进行中被拒绝。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.TypeText)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "press_key",
		Title: "按键组合",
		Description: `按一个组合键。

参数：
- key（必填）：一个组合，如 "ctrl+shift+esc"、"alt+f4"、"enter"、"win+r"。一次一个组合，连打用 type_text。

返回：key（规范化后的写法）、target。

必读的坑：
- 急停按键被这里拒绝，不能合成。原因：系统对注入输入同样会触发全局热键，允许合成等于允许 AI 自己解开急停。被拒时返回错误并说明是哪个键。
- 服务端未提权而目标是提权窗口 → 静默丢弃。
- 急停进行中被拒绝。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.PressKey)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "key_down",
		Title: "按住按键",
		Description: `把一个组合键按住不放，直到 key_up、脚本结束，或急停触发。

参数：
- key（必填）：一个组合，如 "w"、"shift+w"、"ctrl"。按住期间它一直处于按下状态。

返回：key（规范化写法）、already_held（之前是否已经按着）、held_now（当前所有按住的键）、target。

用途：游戏里走路、加速、持续瞄准这类需要「按住一段时间」的操作。press_key 是一次性按下再抬起，做不到这个。

必读的坑：
- 按住的键是服务端的状态。**急停触发时会自动全部松开**，所以不存在「按了急停但 W 还按着、角色一直走」这种情况。
- 断线、进程退出也会松开。但如果进程被强杀，键可能留在按下状态，用 keys_held 查，用 key_up 或 emergency_status 确认。
- 急停进行中被拒绝。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.KeyDown)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "key_up",
		Title: "松开按键",
		Description: `松开一个之前按住的组合键。

参数：
- key（必填）：要松开的组合，写法和按住时一致。

返回：key、was_held（之前确实按着吗）、held_now（还剩哪些按着）、target。

说明：**急停进行中也允许调用**。松开是安全方向，拦住它会让键卡在按下状态，而那正是最不该发生的时候。
提示：如果 was_held=false，说明服务端没记录它按着——可能是进程重启过。这时仍然会发送松开事件，宁可多松一次。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)},
	}, s.KeyUp)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "keys_held",
		Title: "当前按住的键",
		Description: `列出此刻所有被按住不放的键，以及各按了多久。

参数：无。

返回：{count, held[{key, held_for_sec}]}。

用途：按过急停之后，第一件要确认的就是「还有没有键按着」。急停会自动松开，但进程被强杀之类的情况查不到就只能靠这个。
注意：只读，急停期间也能用。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.KeysHeld)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "alt_tab",
		Title: "Alt+Tab 切换窗口",
		Description: `像人一样用 Alt+Tab 切窗口：按住 Alt、按 Tab 唤出切换器、停下来看、给出数字、松 Alt 完成。

参数：
- action（必填）：
  - "open"：按住 Alt 并按 Tab 唤起切换器。**Alt 不放**。
  - "next"：Alt 仍按住时继续按 Tab。
  - "commit"：只松 Alt，完成切换（选择已经对的时候用）。
  - "cancel"：Esc 取消，再松 Alt。
- times（可选）：本次按几次 Tab，默认 1。
- reverse（可选）：反向走，即 Alt+Shift+Tab。按过头一格时用它退回，不用绕一整圈。
- commit（可选，只配合 action="next"）：本call 结束时顺手松掉 Alt，一次完成。

返回：action、tabs_total（累计按了几次）、alt_held（Alt 是否还按着）、front_window、next_step。

**两种用法，选短的**：
- 两步（日常）：alt_tab(action="open") → screenshot → alt_tab(action="next", times=N, commit=true)
- 三步（想再确认一次）：open → next(times=N) → commit

为什么必须分成两次调用：切换器只在 Alt 按住时可见。一次调用里做完整套，等于盲选上一个窗口，模型没有机会瞄准。

必读的坑：
- **Win+Tab 在这个环境里用的人少，优先用这个工具**。
- Alt 按住期间所有按键都会变成组合键，别在外面滥用。急停会自动松开 Alt。
- commit / cancel 在急停期间也允许调用——松手是安全方向。
- 没 open 就 next/commit 会报错：Alt 没按着，Tab 只会移动窗口内的焦点。
- open 之后**一定要截图**再决定 times。窗口顺序按最近使用排，猜不出来。
- **不要把 open 当成「重新开始」**。Alt 已经按着的时候再调 open，会被当成 next（这是有意的：人按住 Alt 再按 Tab 就是往前走一格），返回的 action 会写成 "next"、tabs_total 可能是 0。看到这个组合就说明切换器已经开着，不是工具坏了。
- **每一次 open 都要收尾**：commit 或 cancel，二选一。中间用 key_up 松掉 Alt 也算收尾——那种情况下工具会自己清掉状态，并在返回里给 alt_tab_cleared=true。没有收尾就丢下不管，后面会误判。
- **切换器不出现，先看是不是前台窗口本身不画它**：全屏独占游戏里 Alt+Tab 的缩略图可能不显示，但 commit 依然会切换过去。用截图确认，别只看有没有缩略图。
- **人在用这台电脑**：切换器里出现的窗口顺序，可能因为你刚点过别的东西而变了。open 之后那张截图才是唯一的依据。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.AltTab)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "script_run",
		Title: "运行脚本",
		Description: `一次提交一串动作，后台执行。

参数：
- steps（必填）：动作数组，每项有 op 和各自的字段。支持的 op：
  - move{x,y}、click{x,y,button?,clicks?}、scroll{x,y,delta}
  - drag：两种写法，绝对 from_x/from_y + to_x/to_y，或相对 dx/dy（可带 hold）
  - type{text}、key{key,times?}、key_down{key}、key_up{key}、wait{ms}
- name（可选）：给这个脚本起个名字，出现在状态和日志里。

**并行**：某一步加 "parallel": true，它就和**下一步同时执行**，两者都完成才算这一步结束。
这是「按住 E 的同时转视角」的写法：key_down 和 drag 一起开始，各自结束。只有顺序步骤的话，就得把它塞进一个手势动词里，而那个动词只能覆盖拖拽。

**drag 的 hold**：hold 写成 {"keys": "e"} 或 {"button": "right"}。捕获了指针的游戏只认相对写法，绝对定位会被忽略。

**每步可以抓帧**：在某一步上写 capture_frames（配合 capture_interval_ms / capture_max_edge），那一步就会在前后抓一串低清帧，跑完用 script_frames 取。写在步骤上而不是脚本上，因为抓帧贵，只有部分步骤有值得看的东西。

返回：立即返回 {id, total, state:"running"}，脚本在后台跑。用 script_status 查进度，script_abort 停下，script_frames 取抓到的帧。

坐标：脚本里的 x/y 一律是**物理屏幕像素**，不是截图像素。脚本要可重复，就不能依赖某次截图的缩放。

为什么立刻返回：带 1 秒 wait 的脚本会让调用阻塞 1 秒，期间什么也不告诉你。用 script_status 看进度，script_abort 停下。

必读的坑：
- **同一时间只允许一个脚本**。两个脚本抢一个指针不是并发，是没人赢的竞争。
- 每一步执行前都重查急停，所以急停能在脚本中途生效；重复按键（times）之间也查。
- 校验在开跑之前一次做完：第 9 步才失败的话，前 8 步已经把机器动过了。
- 脚本里 key_down 按住的键会进同一个登记表，急停和中止都会松开。
- 脚本里同样不许合成急停按键。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.ScriptRun)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "script_status",
		Title: "脚本进度",
		Description: `查脚本跑到哪了，或者上一个脚本是怎么结束的。

参数：
- id（可选）：脚本 id；省略=最近的那一个。

返回：{id, name, state, step, total, current_op, elapsed_ms, log[], error?}。
state 取值：running | done | failed | aborted。

说明：日志只保留最近 50 条，type 步骤只记字符数不记内容。只读，急停期间也能用。

必读的坑：
- **elapsed_ms 是「这个脚本跑了多久」，不是「从它开始到现在过了多久」。** 已经结束的脚本，这个数不再变。如果两次查询拿到不同的值，说明它还在跑。
- **急停会把正在跑的脚本一起取消**，不需要你另外调 script_abort。取消后 state 会变成 aborted，被它按住的键也已经释放。
- **程序退出时同理**：正在跑的脚本会被取消，按住的键和鼠标键都会被释放。所以「进程没了但键还按着」不该发生；真遇到了，那是 bug，不是设计。
- 查一个刚被取消的脚本，可能短暂看到 state=running——取消是异步的，等一两轮再查。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.ScriptStatus)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "script_frames",
		Title: "脚本抓的帧",
		Description: `取出脚本运行时按步骤抓的低清帧。

参数：
- id（可选）：脚本 id；省略=最近的那一个。

返回：若干 image/png 内容块 + 一行说明（几张、来自第几步），以及结构化字段 id/frames/steps。

为什么单独一个工具：帧是图，很大。放进 script_status 会让每次轮询都背着十几张图，而轮询正是等脚本跑完时要做的事。

用法：在 script_run 的某一步上写 capture_frames，跑完之后用这个工具取。步骤上不写就没有帧。

注意：只保留最近 8 个脚本的帧；更早的会被丢掉。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, s.ScriptFrames)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "script_abort",
		Title: "中止脚本",
		Description: `停掉正在运行的脚本。

参数：
- id（可选）：要停的脚本 id；省略=当前那个。

返回：{id, stopped, released_keys[], state}。

说明：中止会松掉脚本按住的所有键——脚本死了却留着 W 按着，那不叫停下来，那叫把机器留在半路。
**急停期间也允许调用**：中止是安全方向，按了急停的人不该再等着脚本自己跑完。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false)},
	}, s.ScriptAbort)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "script_save",
		Title: "保存脚本",
		Description: `把一个脚本存进库，之后可以再取出来用。

**不会自动保存。** 每一次 script_run 都是一次性的，跑完就没了；只有调用这个工具才会留下东西。这样库里的每一条都是有人特意存的，不是几十个差不多的拖拽堆在一起。

参数：
- name（必填）：名字，就是以后找它的钥匙。重名会替换，但要传 overwrite=true，免得打错一个字就把原来那个覆盖掉。
- description（可选）：给自己以后看的备注。
- steps（必填）：动作列表，格式和 script_run 一样。
- overwrite（可选）：要替换同名脚本时必须传 true。

返回：name、saved、steps、path、saved_at。

必读的坑：
- **steps 会先校验**。跑不起来的脚本不会被存——否则失败会在很久以后才出现，那时候已经想不起来为什么了。
- 名字最长 64 字符。列表要能扫，太长就不叫列表了。
- 存下来的脚本**不会自动执行**。要跑还是得自己调 script_run，把 steps 传过去。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.ScriptSave)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "script_list",
		Title: "脚本库列表",
		Description: `列出库里保存的脚本。

参数：
- query（可选）：按名字或备注过滤，不区分大小写。

返回：{scripts[], count, path, note?}。每项含 name、description、steps（条数）、saved_at、updated_at、runs。

说明：**列表里不含 steps 内容**。二十个脚本连步骤一起列出来是一堵读不完的墙；要看某一个的步骤用 script_get。

必读的坑：
- 库是空的，和「过滤后没匹配上」是两回事，note 里会分开说。
- path 是文件位置，想备份或者手动编辑就去那儿。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.ScriptList)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "script_get",
		Title: "查看脚本",
		Description: `取出一个保存的脚本，含完整步骤。

参数：
- name（必填）：从 script_list 拿到的名字。

返回：name、description、steps[]、step_count、saved_at、updated_at、runs。

用途：把 steps 原样传给 script_run 就能重跑；或者看一眼当初怎么写的，改几个数再存回去。

注意：**读脚本不会执行它。** 这个工具只返回内容。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.ScriptGet)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "script_delete",
		Title: "删除脚本",
		Description: `从库里删掉一个脚本。

参数：
- name（必填）：要删的名字。

返回：name、deleted、remaining（删完还剩几个）。

必读的坑：
- **删了就没了**，没有回收站。想留着就先 script_get 把 steps 抄出来。
- 名字不存在会报错，不会静默成功——打错字要能发现。
- 这个工具只删库里的副本，不影响正在跑的脚本。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true), IdempotentHint: true},
	}, s.ScriptDelete)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "emergency_status",
		Title: "急停状态",
		Description: `查急停是否生效、绑的是哪两个键、发生过几次。

参数：无。

返回：stopped、hotkey（急停键）、resume_hotkey（解除键）、since、source、stops、resumes、how_to_resume。

说明：只读，急停期间也能用——这样人能看到 AI 停在哪一步。
注意：stopped=true 时所有写操作（鼠标、键盘）都会被拒绝并返回 emergency_stopped，只有截图和只读工具还能用。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.EmergencyStatus)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "emergency_resume",
		Title: "解除急停（永远拒绝）",
		Description: `永远返回错误，不解开急停。

参数：无。

返回：一定是一个错误，说明急停只能由人解除。

为什么存在：如果 AI 能自己解开急停，那急停在「AI 做错事」这个唯一的场景里就是无效的。这个工具存在的意义是把拒绝说清楚，避免反复重试。
正确的解除方式：人在键盘上按解除键，或者在控制面板点「解除急停」。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.EmergencyResume)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "capabilities",
		Title: "能力声明",
		Description: `机器可读的能力声明。在断定某个操作坏了之前，先读它。

参数：无。

返回：
- elevated：本进程是否以管理员运行。
- capture：用的哪个捕获 API、回退是什么、有没有装钩子（永远 false）、有没有注入别的进程（false）、说明。
- input.elevation：能不能操作提权窗口，以及 UIPI 的说明。
- hotkey：急停/解除的键、用的什么机制、AI 能不能解除（永远 false）。
- limits：能不能拍 UAC 安全桌面（不能）、能不能拍全屏应用（gdi-fallback）、有没有元素树、录不录像、支不支持多机。
- emergency：当前是否已急停，哪些工具被拒、哪些还能用、中断粒度。
- tools / read_only_tools：工具清单。

两个静默失败都写在这里：
1. elevated=false 时，点击和按键对提权窗口无效，而且不会报错。
2. 全屏游戏下 DXGI 返回空帧，要靠 gdi 回退。

**动手之前先读这一条：这台电脑有人在用。**
这不是一台专供你操作的机器。坐在它前面的人随时可能动鼠标、动键盘、切窗口、开程序、锁屏。所以：

- **画面和你预期不符，第一反应不要是「工具坏了」。** 先想「是不是有人刚动过」。截图与上一张不同、前台窗口换了、指针位置不对、点下去没反应——都可能是人在操作，不是 bug。
- **任何一次操作之后，唯一可信的是紧接着的那张截图。** 不要拿几分钟前的截图当依据去点击：那段时间里人可能已经把窗口关了、滚动了、切走了。坐标是按上一张截图算的，而上一张可能已经过期。
- **target 字段说的是「执行那一瞬间的前台窗口」，不是「你以为在操作的那个窗口」。** 如果它报的是 explorer.exe 或 msedge.exe 而你以为是游戏，说明前台已经变了——这时候点下去就落在别的窗口上，而工具不会拦你。
- **看见一个不认识的窗口在前台，不要继续操作**，先截图看清楚，或者问一句。
- **长操作之前先确认前台对不对**：script_run、mouse_drag、type_text 这类一次做很多事的，开始前先截图确认。做错方向的代价比多截一张图大。
- 人可能在你操作中途接手。「keys_held」 和 「get_cursor」 是低成本的自检：前者看有没有键卡住，后者看指针是不是你放的那里。

**什么时候该用 capture_frames（操作工具都带这个参数）。**
有些反馈只存在不到一秒：长按开始时的提示条、控件变成可用时闪一下的高亮、点了没反应时那句「为什么不能点」。操作做完再截图，这些已经消失了，于是很容易得出「没反应」的结论——而它其实反应过。

- 在游戏里测长按、蓄力、持续按住这类操作时，用它。
- 测一个按钮或控件到底有没有生效时，用它。比如有些游戏选队伍：不选人就不能开始，点了「开始」没反应，是因为条件没满足。多帧能看见那句提示，单帧只能看见一个没动的界面。
- 反过来：**如果多帧里一点变化都没有，那才是真的没反应。** 这时可以放心地说「点了没效果」，而不是怀疑自己看漏了。

**参数怎么给**：capture_frames 是要几帧，capture_interval_ms 是间隔。**给多少就抓多少，间隔也是照给的算**——所以 10 帧 × 100ms 大约多花一秒。推荐就是 10 帧 / 100ms：一秒的覆盖，够看清一次淡出或一条提示，又不至于变成一段视频。

注意帧是**在动作前后连续抓的**，不只在动作执行的那一瞬间。多数值得看的东西（淡出、提示条、状态变化）发生在输入送达**之后**，所以抓完才返回。

代价是每帧一张图、各自算 token，所以默认关着。看不到变化再加大帧数或缩短间隔。

**输入检测是怎么做的，以及它测不到什么。**
每次工具调用前后各读一次「最后一次输入的时间」和「指针位置」，落在本程序 SendInput 时间区间里的算自己的，其余算别人的。**没有装钩子，也没有定时轮询**——只在调用边界读，空闲时一次都不读。用的都是文档化的只读接口（GetLastInputInfo、GetCursorPos、GetTickCount），不是 SetWindowsHookEx。

测不到的三件事，别当成「一切正常」：
- **数不出次数。** 底层只能读到「最后一次输入发生在什么时候」，两秒内点五下和点一下看起来一样。所以报告里说的是「几段区间」，不是「几次输入」。
- **锁定指针时不知道指针去了哪。** 游戏把指针钉住时位置不变，只能知道「有人动过」。
- **键盘只知道「有」，不知道是哪个键。**

**另一类同源的误判：状态是工具自己的，不一定是机器的。**
「alt_tab」 认为自己在按着 Alt、某个键在 registry 里登记着、脚本还在跑——这些是工具的记忆。人手动松开、程序被重启、窗口被切走，都可能让记忆和现实对不上。对不上时的判据永远是：「keys_held」、「get_cursor」、「emergency_status」、一张新截图。不要凭工具的返回值推断机器的状态。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.Capabilities)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "update_check",
		Title: "检查更新",
		Description: `问 GitHub 有没有比当前更新的版本。**只读，不下载、不改任何文件。**

参数：无。

返回：current（本机版本）、latest（最新发布版）、update_available、release_url、published_at、updater_found、updater_path、note。

说明：检查失败时 note 会说明原因，而且**「查不到」不等于「已是最新」**——这两种情况在返回里分得开。

必读的坑：
- 需要联网。离线或 GitHub 不可达时会返回 note 说明，不是工具错误。
- 只比较版本号，不校验签名。
- 要真正安装得用 update_apply，而且它要求 confirm=true。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.UpdateCheck)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "update_apply",
		Title: "安装更新",
		Description: `启动 update.exe，把 winmcp.exe 换成新版本。

参数：
- confirm（必填）：**必须是 true**。不传就只拒绝并说明会发生什么，不改任何东西。
- restart（可选）：换完之后启动新版本。

返回：started、command、note。

**这个操作会结束当前服务。** 因为 Windows 不允许覆盖正在运行的 exe，所以流程是：启动 update.exe → 本进程退出 → update.exe 等文件释放 → 换掉 → （可选）启动新版。

必读的坑：
- **已经是最新（或比最新还新）时什么都不会做**：不会启动 update.exe，进程不退出，started=false，note 说明原因。只有真的存在更新版本才会换。
- **急停期间会被拒绝**：换掉 exe 意味着进程结束，急停状态也跟着没了，所以急停按着的时候不能调用。
- 启动前会先查一次最新版本；查不到就不启动，报错说明原因，不会去关服务。
- 旧的 exe 会保留成 winmcp.exe.old，出问题可以换回去。
- 要求 update.exe 和 winmcp.exe 在同一个目录。不在就报错，让你手动下载。
- 装到 Program Files 这类需要管理员权限的目录时，update.exe 也得是管理员运行。
- 调用后本进程约一秒内退出，MCP 连接会断；换文件需要一两秒，update.exe 会重试等文件释放。`,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(true)},
	}, s.UpdateApply)

	mcp.AddTool(srv, &mcp.Tool{
		Name:  "unexpected_inputs",
		Title: "预期外的输入",
		Description: `报告自上次工具调用以来，检测到的「不是本程序发的」输入。

参数：无。

返回：windows（有几段采样区间里出现了预期外的输入）、during_call（其中发生在工具调用执行期间的段数）、first_at / last_at、span_ms、path（指针大致走过的位置，最多 12 个点）、pointer_locked、sampled、note。

**windows 是「区间数」，不是「输入次数」。** 底层只能读到「最后一次输入发生在什么时候」，数不出点了几下。两秒内点五下和点一下，看起来完全一样。所以这里给的是时间窗，不是一个看起来精确但没意义的数字。

怎么实现的：每次工具调用前后各读一次「最后一次输入的 tick」和「指针位置」。落在本程序 SendInput 时间区间里的算自己的，其余算别人的。**没有装钩子，也没有定时轮询**——只在调用边界读，空闲时一次都不读。

为什么要有这个工具：画面和你预期不符的时候，「工具坏了」和「有人动过」看起来一模一样。分不清这两者，就会去修一个本来没坏的工​具。

必读的坑：
- 默认情况下每次工具返回都会附一行提示，只有真的检测到时才有。这个工具是拿详情用的。
- 游戏锁定指针时，指针位置不变，只能知道「有人动过」，不知道动在哪。
- 键盘输入只能知道「有」，不知道是哪个键——读不到键值，这是不用钩子的代价。
- 跨会话不保留：进程重启后计数从零开始。`,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
	}, s.UnexpectedInputs)
}

func ptr[T any](v T) *T { return &v }

// ---- unexpected inputs ----

// UnexpectedInputsIn has no parameters.
type UnexpectedInputsIn struct{}

// UnexpectedInputsOut is the simplified view of input this program did not send.
type UnexpectedInputsOut struct {
	// Windows is how many sampling intervals contained such input. It is not a count
	// of inputs: the API cannot support that, and a precise-looking wrong number is
	// worse than an honest interval count.
	Windows    int      `json:"windows"`
	DuringCall int      `json:"during_call,omitempty"`
	FirstAt    string   `json:"first_at,omitempty"`
	LastAt     string   `json:"last_at,omitempty"`
	SpanMs     int      `json:"span_ms,omitempty"`
	Path       []string `json:"path,omitempty"`
	Locked     bool     `json:"pointer_locked,omitempty"`
	Sampled    int      `json:"sampled"`
	Note       string   `json:"note"`
}

// UnexpectedInputs reports what the detector saw since the last tool call.
//
// It is a separate tool rather than only a line on every result because the detail is
// bulky and almost never needed: the one-line note answers "should I distrust this
// result", and this answers "what exactly happened".
func (s *Server) UnexpectedInputs(ctx context.Context, _ *mcp.CallToolRequest, _ UnexpectedInputsIn) (*mcp.CallToolResult, UnexpectedInputsOut, error) {
	if s.Watch == nil {
		return nil, UnexpectedInputsOut{}, fmt.Errorf("the input detector is not running in this build")
	}
	// A reading is taken here too, so calling this tool does not itself look like
	// silence: without it, "windows: 0" would mean "nothing since the last call",
	// which a reader could mistake for "nothing at all".
	s.Watch.Observe(s.Desktop.SampleInput("unexpected_inputs"))
	r := s.Watch.Drain()

	out := UnexpectedInputsOut{
		Windows:    r.Windows,
		DuringCall: r.DuringCall,
		FirstAt:    r.FirstAt,
		LastAt:     r.LastAt,
		SpanMs:     r.SpanMs,
		Path:       r.Path,
		Locked:     r.PointerLocked,
		Sampled:    r.Sampled,
	}
	switch {
	case r.Windows == 0:
		out.Note = "自上次调用以来没有检测到预期外的输入。"
	case r.DuringCall > 0:
		out.Note = "有输入发生在工具调用执行期间。如果你怀疑某次操作没生效，先重新截图确认画面。"
	default:
		out.Note = "有输入发生在两次调用之间。可能是人在操作这台电脑；如果你要基于画面做下一步，先截一张新图。"
	}
	return nil, out, nil
}

// ---- screenshot ----

// ScreenshotIn are the parameters of the screenshot tool.
type ScreenshotIn struct {
	CaptureFrames
	MonitorIndex *int   `json:"monitor_index,omitempty" jsonschema:"which display to capture, from list_monitors; omit for the primary"`
	Downscale    *int   `json:"downscale,omitempty" jsonschema:"longest edge of the returned image in pixels; omit for 1280, which is where vision models are most accurate; 0 keeps native size"`
	Backend      string `json:"backend,omitempty" jsonschema:"capture route: \"auto\" (default), \"dxgi\" (Desktop Duplication) or \"gdi\" (BitBlt); auto falls back to gdi when duplication is unavailable"`
	ShowCursor   bool   `json:"show_cursor,omitempty" jsonschema:"draw the real pointer bitmap into the image; forces gdi. Prefer cursor_mark, which draws a crosshair without changing the capture backend"`
	Grid         bool   `json:"grid,omitempty" jsonschema:"overlay a labelled coordinate grid at a readable spacing. Use it when you are about to click something: the label on a line is that pixel coordinate, whatever size your client renders the picture at"`
	// CursorMark is the cheap, backend-neutral way to see the pointer. It is a
	// pointer, not a default: turning it on costs nothing but a little drawing, and
	// it answers the question that costs the most debugging time.
	CursorMark *bool `json:"cursor_mark,omitempty" jsonschema:"draw a crosshair at the pointer's position, plus a magnified inset around it. DEFAULT true. Unlike show_cursor this does NOT force gdi, so a fullscreen game is still captured through dxgi. Set false for a clean picture"`
	// CursorZoom is the magnifier radius in SOURCE pixels, before any downscale.
	CursorZoom *int `json:"cursor_zoom,omitempty" jsonschema:"half-size of the magnified inset around the pointer, in source pixels; omit for 75, 0 to disable. 75 shows the pointer and what it is on; larger covers more of the picture"`
	// CursorZoomScale multiplies the inset.
	CursorZoomScale *int `json:"cursor_zoom_scale,omitempty" jsonschema:"how much the inset magnifies; omit for 2. 1 means no magnification, 3 or 4 for very small UI"`
	// Scale is the fraction of native resolution, as "1", "1/2" or "1/4".
	//
	// It is offered alongside downscale because a fraction is exact: at 1/2 one model
	// pixel covers exactly 2x2 physical pixels, so a coordinate read off the picture
	// maps to one physical pixel with no rounding. A pixel count like 1280 does not
	// have that property on any screen that is not 2560 wide.
	Scale *string `json:"scale,omitempty" jsonschema:"fraction of native resolution: \"1\", \"1/2\" (default) or \"1/4\". 1/2 is exact — one model pixel covers exactly 2x2 screen pixels — which makes coordinates land precisely. Overrides downscale when both are given"`
	// Tile splits the picture so a client's own downscale cannot destroy the detail.
	Tile *bool `json:"tile,omitempty" jsonschema:"split the picture into pieces whose longest edge is under 1800, so a client that shrinks large images cannot destroy detail. Use it when you need to READ something small, not for routine looking: every piece is a separate image and costs tokens"`
	// Frame puts the picture inside a margin that carries coordinate rulers, the
	// pointer position and a status line, so nothing is drawn over the screen itself.
	Frame *bool `json:"frame,omitempty" jsonschema:"place the picture inside a margin with coordinate rulers, the pointer position as guide lines, and a one-line status. Nothing is drawn over the screen itself, so no pixel of the picture is covered. Costs a bigger image, so it is off by default"`
	// CursorInset places the magnified inset. A caller's choice because what it covers
	// is application-specific.
	CursorInset *string `json:"cursor_inset,omitempty" jsonschema:"where the magnified view goes: \"separate\" (default) returns it as a SECOND image block so it covers nothing; \"br\"/\"bl\"/\"tr\"/\"tl\" paste it into a corner of the screenshot; \"none\" omits it"`
}

// ScreenshotOut is the text block returned next to the image.
type ScreenshotOut struct {
	Monitor      string  `json:"monitor"`
	MonitorIndex int     `json:"monitor_index"`
	Backend      string  `json:"backend"`
	BackendNote  string  `json:"backend_note,omitempty"`
	ImageWidth   int     `json:"image_width"`
	ImageHeight  int     `json:"image_height"`
	NativeWidth  int     `json:"native_width"`
	NativeHeight int     `json:"native_height"`
	Scale        float64 `json:"scale"`
	ScreenX      int     `json:"screen_x"`
	ScreenY      int     `json:"screen_y"`
	ScreenWidth  int     `json:"screen_width"`
	ScreenHeight int     `json:"screen_height"`
	CapturedAt   string  `json:"captured_at"`
	// CoordSpace restates the contract so a model that reads only this block
	// still knows what to do with the numbers.
	CoordSpace string `json:"coord_space"`
	// Warning is set when the frame looked like a failed capture.
	Warning string `json:"warning,omitempty"`
	// Cursor is where the pointer was, in both coordinate spaces, plus what the
	// system says about it. Present whenever a mark was drawn.
	Cursor *CursorOut `json:"cursor,omitempty"`
}

// CursorOut is the pointer as the screenshot saw it.
type CursorOut struct {
	// ScreenX, ScreenY are physical screen pixels: what mouse tools take with
	// coord_space="screen".
	ScreenX int `json:"screen_x"`
	ScreenY int `json:"screen_y"`
	// ModelX, ModelY are the same point on THIS image, which is what mouse tools
	// take by default.
	ModelX int `json:"model_x"`
	ModelY int `json:"model_y"`
	// Visible is whether the system reports the cursor as showing. false with a mark
	// on screen means the application hid the pointer and is drawing its own.
	Visible bool `json:"visible"`
	// Suppressed is the system withholding the pointer entirely (a touch session, a
	// desktop with no pointer). Different from hidden by the application.
	Suppressed bool `json:"suppressed,omitempty"`
	// Clipped is a fact from GetClipCursor: the pointer is confined to less than the
	// desktop, which is what an application that took the pointer does.
	Clipped bool `json:"clipped,omitempty"`
	// ClipW, ClipH are the size of that confinement. A few pixels across means the
	// pointer is pinned, which is the strongest form.
	ClipW int `json:"clip_width,omitempty"`
	ClipH int `json:"clip_height,omitempty"`
	// Centred is a hint: the pointer sits on a monitor's centre pixel. On its own it
	// means very little — a hand resting there looks the same — so it is reported
	// beside Clipped rather than instead of it.
	Centred bool `json:"centred_hint,omitempty"`
}

// Screenshot captures a display and returns it as an image content block.
func (s *Server) Screenshot(ctx context.Context, _ *mcp.CallToolRequest, in ScreenshotIn) (*mcp.CallToolResult, ScreenshotOut, error) {
	idx := -1
	if in.MonitorIndex != nil {
		idx = *in.MonitorIndex
	}
	cfg := s.settings()
	maxEdge := cfg.Downscale
	if in.Downscale != nil {
		maxEdge = *in.Downscale
	}
	// scale wins over downscale when both are given: a caller who names a fraction has
	// said something exact, and silently honouring the pixel count instead would be the
	// kind of quiet override that produces "the coordinates are off" later.
	// The call's own scale wins; otherwise the configured one; otherwise the pixel
	// count. A fraction is exact and a pixel count is not, so the fraction is preferred
	// wherever one is available.
	scaleText := ""
	if in.Scale != nil {
		scaleText = *in.Scale
	} else if cfg.Scale != "" {
		scaleText = cfg.Scale
	}
	if scaleText != "" {
		sc, err := platform.ParseScale(scaleText)
		if err != nil {
			return nil, ScreenshotOut{}, err
		}
		if mon, err := s.Desktop.Monitors(ctx); err == nil && len(mon) > 0 {
			idx := 0
			if in.MonitorIndex != nil {
				idx = *in.MonitorIndex
			} else if cfg.MonitorIndex >= 0 {
				idx = cfg.MonitorIndex
			}
			if idx >= 0 && idx < len(mon) {
				maxEdge = sc.LongEdge(mon[idx].PixelWidth, mon[idx].PixelHeight)
			}
		}
	}
	backend := in.Backend
	if backend == "" {
		backend = cfg.Backend
	}
	if in.MonitorIndex == nil && cfg.MonitorIndex >= 0 {
		// Only a non-negative configured index is a default; -1 means "the
		// primary", which is what an omitted argument already does.
		idx = cfg.MonitorIndex
	}
	if maxEdge < 0 {
		return nil, ScreenshotOut{}, fmt.Errorf("downscale=%d is negative; pass 0 for native size or a positive longest edge", maxEdge)
	}

	// cursor_mark defaults to true. It costs a little drawing and answers the
	// question that eats the most debugging time — "is the pointer where I think it
	// is" — without forcing GDI the way show_cursor does.
	mark := true
	if in.CursorMark != nil {
		mark = *in.CursorMark
	}
	zoom := 75
	if in.CursorZoom != nil {
		zoom = *in.CursorZoom
	}
	zoomScale := 2
	if in.CursorZoomScale != nil {
		zoomScale = *in.CursorZoomScale
	}
	if zoom < 0 {
		return nil, ScreenshotOut{}, fmt.Errorf("cursor_zoom=%d is negative; pass 0 to disable the inset or a positive radius", zoom)
	}
	if zoomScale < 1 {
		return nil, ScreenshotOut{}, fmt.Errorf("cursor_zoom_scale=%d must be at least 1", zoomScale)
	}
	// "separate" is the default because a pasted box covers whatever was in that
	// corner, and no corner is safe in every application.
	inset := "separate"
	if in.CursorInset != nil {
		inset = *in.CursorInset
	}
	switch inset {
	case "separate", "br", "bl", "tr", "tl", "none":
	default:
		return nil, ScreenshotOut{}, fmt.Errorf("cursor_inset=%q; use \"separate\", \"br\", \"bl\", \"tr\", \"tl\" or \"none\"", inset)
	}

	tileLimit := 0
	if in.Tile != nil && *in.Tile {
		tileLimit = platform.TileLimit
	}
	useFrame := in.Frame != nil && *in.Frame
	// Frame and tile are refused together, not silently combined.
	//
	// Tiling cuts the picture into pieces; a frame puts rulers and a status line around
	// it. Cut a framed picture and every piece carries a fragment of a margin whose
	// numbers describe the whole — which cannot be read back. Refusing names the choice;
	// combining would produce pieces that look valid and mean nothing.
	if useFrame && in.Grid {
		return nil, ScreenshotOut{}, fmt.Errorf(
			"frame=true and grid=true cannot be combined: the frame's whole promise is that no pixel of the picture is drawn on, " +
				"and a grid is drawn on the picture. The frame already carries rulers along two edges, which is the same information without covering anything")
	}
	if useFrame && tileLimit > 0 {
		return nil, ScreenshotOut{}, fmt.Errorf(
			"frame=true and tile=true cannot be combined: tiling would cut the rulers and the status line into different pieces, " +
				"and each piece would carry numbers that describe the whole picture. Use frame for coordinates, or tile for detail, not both")
	}

	shot, err := s.Desktop.Capture(ctx, platform.CaptureRequest{
		MonitorIndex:      idx,
		MaxEdge:           maxEdge,
		Backend:           backend,
		ShowCursor:        in.ShowCursor,
		Grid:              in.Grid,
		CursorMark:        mark,
		CursorZoomRadius:  zoom,
		CursorZoomScale:   zoomScale,
		CursorInsetCorner: inset,
		TileLimit:         tileLimit,
		Frame:             useFrame,
	})
	if err != nil {
		return nil, ScreenshotOut{}, err
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, shot.Image); err != nil {
		return nil, ScreenshotOut{}, fmt.Errorf("encoding the screenshot as PNG: %w", err)
	}
	// The zoom travels as its own image block. A client that renders only the first
	// image loses the magnifier, not the screenshot — which is the right failure.
	var zoomBuf bytes.Buffer
	if shot.Zoom != nil {
		if err := png.Encode(&zoomBuf, shot.Zoom); err != nil {
			return nil, ScreenshotOut{}, fmt.Errorf("encoding the zoom as PNG: %w", err)
		}
	}

	s.rememberPlan(shot.Plan)

	out := ScreenshotOut{
		Monitor:      shot.MonitorName,
		MonitorIndex: shot.MonitorIndex,
		Backend:      string(shot.Backend),
		BackendNote:  shot.Note,
		ImageWidth:   shot.Width,
		ImageHeight:  shot.Height,
		NativeWidth:  shot.NativeWidth,
		NativeHeight: shot.NativeHeight,
		Scale:        shot.Plan.FX,
		ScreenX:      shot.Bounds[0],
		ScreenY:      shot.Bounds[1],
		ScreenWidth:  shot.Bounds[2],
		ScreenHeight: shot.Bounds[3],
		CapturedAt:   shot.CapturedAt,
		CoordSpace:   fmt.Sprintf("model pixels on this %dx%d image; mouse tools take them as-is", shot.Width, shot.Height),
	}
	if shot.Cursor != nil {
		mx, my := shot.Plan.ScreenToModel(shot.Cursor.X, shot.Cursor.Y)
		out.Cursor = &CursorOut{
			ScreenX:    shot.Cursor.X,
			ScreenY:    shot.Cursor.Y,
			ModelX:     int(mx + 0.5),
			ModelY:     int(my + 0.5),
			Visible:    shot.Cursor.Visible,
			Suppressed: shot.Cursor.Suppressed,
			Clipped:    shot.Cursor.Clipped,
			ClipW:      shot.Cursor.ClipW,
			ClipH:      shot.Cursor.ClipH,
			Centred:    shot.Cursor.Centred,
		}
	}
	if shot.Uniform {
		out.Warning = "every pixel in this frame is identical. With backend=auto both capture paths were already tried " +
			"(dxgi, then gdi), so this is either the UAC secure desktop, a locked session, or a display that is off. " +
			"Do not click based on this image."
	}

	s.Logf("screenshot monitor=%d backend=%s %dx%d (native %dx%d)",
		shot.MonitorIndex, shot.Backend, shot.Width, shot.Height, shot.NativeWidth, shot.NativeHeight)

	// The image goes in its own content block, followed by a one-line text block.
	//
	// The structured content already carries every field, but plenty of clients show
	// a tool result as "the image" and nothing else — and then the one thing a reader
	// needs to know, which backend produced this picture, is invisible. A fallback
	// capture looks exactly like a normal one; without this line nobody can tell that
	// duplication was empty and GDI answered.
	// The scale is printed because it is the one number a caller can silently get
	// wrong: at scale 1.00 model coordinates equal screen coordinates, and at 0.67
	// they do not. Guessing it from the image size means guessing.
	scale := 1.0
	if shot.NativeWidth > 0 {
		scale = float64(shot.Width) / float64(shot.NativeWidth)
	}
	// Both sizes are printed, with different words, because they differ and the
	// difference is the whole coordinate contract: the image is what you click on, the
	// screen is what those pixels land on.
	summary := fmt.Sprintf(
		"本图 %dx%d 像素（坐标系就是它）· 屏幕 %dx%d 物理像素 · scale %.3f · 后端 %s · %s",
		shot.Width, shot.Height, shot.NativeWidth, shot.NativeHeight,
		scale, shot.Backend, shot.MonitorName)
	if in.ShowCursor {
		summary += " · 已画入光标"
	}
	if in.Grid {
		summary += " · 已叠加坐标网格"
	}
	if out.Cursor != nil {
		summary += fmt.Sprintf("\n光标 屏幕(%d,%d) · 本图(%d,%d)",
			out.Cursor.ScreenX, out.Cursor.ScreenY, out.Cursor.ModelX, out.Cursor.ModelY)
		if !out.Cursor.Visible {
			summary += " · 系统报告光标已隐藏（应用可能自己画了准星）"
		}
		if out.Cursor.Suppressed {
			summary += " · 系统抑制了光标（触控会话或无指针桌面）"
		}
		if out.Cursor.Clipped {
			summary += fmt.Sprintf(" · 指针被限制在 %dx%d 的区域内（系统记录的，不是推断）", out.Cursor.ClipW, out.Cursor.ClipH)
			if out.Cursor.ClipW <= 8 && out.Cursor.ClipH <= 8 {
				summary += "，基本钉死在一个点上"
			}
		}
		if out.Cursor.Centred {
			summary += " · 指针正好在屏幕中心（只是位置，不说明被捕获）"
		}
		if shot.Zoom != nil {
			summary += " · 第 2 张图是光标周围的放大图（不影响第 1 张的完整画面）"
		}
	}
	summary += "\n注意：本图在你那边可能被客户端再次缩放显示。坐标一律按上面「本图」的像素算，" +
		"不要按你看到的显示尺寸估。要确凿的数字就用 grid=true，线旁的数字就是像素坐标。"
	if !platform.Elevated() {
		summary += "\nNOTE: this server is NOT elevated. Windows silently discards injected input aimed at a higher-integrity window (a game with an anti-cheat driver, an elevated app), so clicks and keys may do nothing with no error. Run the server as administrator if the target is elevated."
	}
	if shot.Note != "" {
		summary += "\n" + shot.Note
	}
	if out.Warning != "" {
		summary += "\nWARNING: " + out.Warning
	}
	content := []mcp.Content{}
	if len(shot.Tiles) > 0 {
		// Tiled: the pieces replace the whole picture, because sending both would
		// double the tokens and the whole picture is the one the client would shrink.
		for _, tile := range shot.Tiles {
			var tb bytes.Buffer
			if err := png.Encode(&tb, tile.Image); err != nil {
				return nil, ScreenshotOut{}, fmt.Errorf("encoding tile %s as PNG: %w", tile.Label, err)
			}
			content = append(content, &mcp.ImageContent{MIMEType: "image/png", Data: tb.Bytes()})
		}
		summary += "\n这张图被切成 " + fmt.Sprint(len(shot.Tiles)) + " 块发出，每块长边 ≤ " +
			fmt.Sprint(platform.TileLimit) + "，避免客户端再压一次。按 " +
			tilesLegend(shot.Tiles) + " 的顺序排列；坐标仍按整张图的坐标系（见上方 本图 WxH）。"
	} else {
		content = append(content, &mcp.ImageContent{MIMEType: "image/png", Data: buf.Bytes()})
		if zoomBuf.Len() > 0 {
			content = append(content, &mcp.ImageContent{MIMEType: "image/png", Data: zoomBuf.Bytes()})
		}
	}
	content = append(content, &mcp.TextContent{Text: summary})
	return &mcp.CallToolResult{Content: content}, out, nil
}

// tilesLegend names the pieces in the order they were sent, so a model can tell which
// picture is which without guessing from content.
func tilesLegend(tiles []platform.Tile) string {
	parts := make([]string, 0, len(tiles))
	for _, t := range tiles {
		parts = append(parts, fmt.Sprintf("%s(%d,%d %dx%d)", t.Label, t.X, t.Y, t.W, t.H))
	}
	return strings.Join(parts, " → ")
}

// rememberPlan caches a plan for later coordinate conversion.
//
// A window capture's plan does NOT become "the last plan". That plan maps a picture of one
// window, whose origin is somewhere on the screen; the display plan maps a picture of the
// whole screen, whose origin is the screen's. Overwriting the latter with the former means
// the next default coord_space="model" call adds the window's origin to a coordinate that
// was already a screen pixel — and every click lands shifted by however far the window is
// from the top-left corner.
//
// This was the second half of the "window captures are off" bug: a window capture poisoned
// the plan that the display capture had established.
func (s *Server) rememberPlan(p coord.Plan) {
	if p.NativeW <= 0 || p.ScaledW <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.DisplayIndex < 0 {
		// A window plan is kept apart, under its own key, for a caller that explicitly
		// names the window. It never becomes the default.
		s.windowPlans[p.DeviceName] = p
		return
	}
	s.plans[p.DisplayIndex] = p
	s.last = p
	s.have = true
}

// planFor returns the plan a coordinate conversion should use.
//
// With a monitor index it is that monitor's plan. Without one it is the last
// screenshot's, which is what "the image you just looked at" means.
func (s *Server) planFor(monitor *int) (coord.Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if monitor != nil {
		p, ok := s.plans[*monitor]
		if !ok {
			return coord.Plan{}, fmt.Errorf("%w: no screenshot of monitor_index %d yet, so model coordinates cannot be mapped. Call screenshot first, or pass coord_space=\"screen\" with physical pixels.",
				platform.ErrNoPlan, *monitor)
		}
		return p, nil
	}
	if !s.have {
		return coord.Plan{}, fmt.Errorf("%w: call screenshot first so there is an image to map model coordinates onto, or pass coord_space=\"screen\" with physical pixels.",
			platform.ErrNoPlan)
	}
	return s.last, nil
}

// resolve turns a coordinate pair into a virtual-screen pixel.
//
// coord_space="model" (the default) maps through the cached plan;
// coord_space="screen" takes the numbers as physical pixels. The escape hatch
// matters: a caller that already knows the pixel it wants should not have to
// take a screenshot to say so.
func (s *Server) resolve(x, y float64, space string, monitor *int) (int, int, coord.Plan, error) {
	switch space {
	case "screen":
		return int(round(x)), int(round(y)), coord.Plan{}, nil
	case "", "model":
		p, err := s.planFor(monitor)
		if err != nil {
			return 0, 0, coord.Plan{}, err
		}
		sx, sy := p.ModelToScreen(x, y)
		return sx, sy, p, nil
	}
	return 0, 0, coord.Plan{}, fmt.Errorf("unknown coord_space %q: use \"model\" (coordinates on the last screenshot) or \"screen\" (physical pixels)", space)
}

func round(v float64) float64 {
	if v < 0 {
		return float64(int(v - 0.5))
	}
	return float64(int(v + 0.5))
}

// writeGuard runs the stop check and returns the refusal as a tool error.
func (s *Server) writeGuard(op string) error {
	return s.State.BeforeWrite(op)
}

// describeTarget records where the input is going. It is called before a write so
// the log says which window received it.
func (s *Server) describeTarget(ctx context.Context) string {
	target, err := s.Desktop.Foreground(ctx)
	if err != nil {
		return "unknown"
	}
	return target
}

// marshalMeta renders a value as compact JSON for a text block.
func marshalMeta(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// ---- monitors, cursor, capabilities ----

// ListMonitorsIn has no parameters.
type ListMonitorsIn struct{}

// ListMonitorsOut is the display list.
type ListMonitorsOut struct {
	Monitors []platform.Monitor `json:"monitors"`
	Count    int                `json:"count"`
}

// ListMonitors lists the displays.
func (s *Server) ListMonitors(ctx context.Context, _ *mcp.CallToolRequest, _ ListMonitorsIn) (*mcp.CallToolResult, ListMonitorsOut, error) {
	ms, err := s.Desktop.Monitors(ctx)
	if err != nil {
		return nil, ListMonitorsOut{}, err
	}
	return nil, ListMonitorsOut{Monitors: ms, Count: len(ms)}, nil
}

// GetCursorIn has no parameters.
type GetCursorIn struct{}

// GetCursorOut reports the pointer.
type GetCursorOut struct {
	X int `json:"x"`
	Y int `json:"y"`
	// ModelX/ModelY are the same point on the last screenshot, when there is one.
	ModelX     *float64 `json:"model_x,omitempty"`
	ModelY     *float64 `json:"model_y,omitempty"`
	CoordSpace string   `json:"coord_space"`
}

// GetCursor reports the pointer position.
func (s *Server) GetCursor(ctx context.Context, _ *mcp.CallToolRequest, _ GetCursorIn) (*mcp.CallToolResult, GetCursorOut, error) {
	c, err := s.Desktop.Cursor(ctx)
	if err != nil {
		return nil, GetCursorOut{}, err
	}
	out := GetCursorOut{X: c.X, Y: c.Y, CoordSpace: "x and y are physical screen pixels"}
	s.mu.Lock()
	have, last := s.have, s.last
	s.mu.Unlock()
	if have && last.Bounds.Contains(c.X, c.Y) {
		mx, my := last.ScreenToModel(c.X, c.Y)
		out.ModelX, out.ModelY = &mx, &my
		out.CoordSpace = "x and y are physical screen pixels; model_x and model_y are the same point on the last screenshot"
	}
	return nil, out, nil
}

// CapabilitiesIn has no parameters.
type CapabilitiesIn struct{}

// CapabilitiesOut is the machine-readable declaration from the plan.
type CapabilitiesOut struct {
	// Elevated reports whether this process can inject input into elevated windows.
	// It is not decoration: a lower-integrity process can screenshot an elevated
	// target and cannot touch it, and nothing reports that at the point of failure.
	Elevated       bool          `json:"elevated"`
	Capture        CaptureCaps   `json:"capture"`
	Hotkey         HotkeyCaps    `json:"hotkey"`
	Input          InputCaps     `json:"input"`
	HooksInstalled []string      `json:"hooks_installed"`
	Tools          []string      `json:"tools"`
	ReadOnlyTools  []string      `json:"read_only_tools"`
	Limits         LimitsCaps    `json:"limits"`
	Emergency      EmergencyCaps `json:"emergency"`
}

// CaptureCaps says how the screen is read.
type CaptureCaps struct {
	Backend  string `json:"backend"`
	Fallback string `json:"fallback"`
	API      string `json:"api"`
	Hooking  bool   `json:"hooking"`
	Injects  bool   `json:"injects_into_other_processes"`
	Notes    string `json:"notes"`
}

// InputCaps says how the pointer and keyboard are driven, and the one constraint
// that silently disables them.
type InputCaps struct {
	Method string `json:"method"`
	// Elevation is whether this process can reach elevated windows. Windows discards
	// input injected by a lower-integrity process into a higher-integrity window, and
	// reports nothing: SendInput says the events were inserted, and they disappear at
	// delivery. A game with an anti-cheat driver runs elevated, so a normal-user server
	// can screenshot it and cannot click it.
	Elevation ElevationCaps `json:"elevation"`
}

// ElevationCaps is the UIPI state.
type ElevationCaps struct {
	// Elevated is whether the server itself runs as administrator.
	Elevated bool `json:"elevated"`
	// ReachesElevatedTargets is Elevated: false means clicks on an elevated window
	// silently do nothing.
	ReachesElevatedTargets bool   `json:"reaches_elevated_targets"`
	Note                   string `json:"note"`
}

// HotkeyCaps says how the stop is operated.
type HotkeyCaps struct {
	Stop   string `json:"stop"`
	Resume string `json:"resume"`
	Method string `json:"method"`
	// AIPeriod canClearStop states the rule the tool layer enforces.
	AICanClearStop bool `json:"ai_can_clear_stop"`
}

// LimitsCaps lists what the tool can and cannot do, so a caller does not spend
// calls discovering it.
type LimitsCaps struct {
	// CapturesUAC is false: the secure desktop belongs to a different session and
	// neither backend can see it.
	CapturesUAC bool `json:"captures_uac_secure_desktop"`
	// CapturesFullscreenApps is "gdi-fallback" when backend=auto can capture a
	// fullscreen application, and "no" otherwise.
	//
	// It is a string rather than a bool because the honest answer is not yes or no.
	// Desktop Duplication cannot: it reads what DWM composited, and a fullscreen
	// app's swapchain is not in that composition, so duplication returns a correct
	// picture of an empty layer. GDI reads the display surface and usually can. A
	// caller told "false" would skip screenshots on a game it could have seen; one
	// told "true" would trust a black frame.
	CapturesFullscreenApps string `json:"captures_fullscreen_apps"`
	UIATree                bool   `json:"ui_element_tree"`
	RecordsVideo           bool   `json:"records_video"`
	MultiMachine           bool   `json:"multi_machine"`
}

// EmergencyCaps explains the stop semantics.
type EmergencyCaps struct {
	// Engaged reports the current state.
	Engaged bool `json:"engaged"`
	// MixedTools are tools whose behaviour splits by argument, with the rule spelled
	// out. Putting them in either list would be a lie in one direction: alt_tab "open"
	// changes what the next keypress does, while alt_tab "commit" only lets go of Alt.
	MixedTools map[string]string `json:"mixed_tools,omitempty"`
	// RefusedTools are the tools that do nothing while it is engaged.
	RefusedTools []string `json:"refused_tools"`
	// AllowedTools still work, so a person can see where the AI got to.
	AllowedTools []string `json:"allowed_tools"`
	// ReleasesHeldKeys is true: the stop lets go of every held key before returning, so
	// nothing stays pressed on a machine that has been told to stop.
	ReleasesHeldKeys     bool   `json:"releases_held_keys"`
	InterruptGranularity string `json:"interrupt_granularity"`
}

// Capabilities reports the declaration.
func (s *Server) Capabilities(ctx context.Context, _ *mcp.CallToolRequest, _ CapabilitiesIn) (*mcp.CallToolResult, CapabilitiesOut, error) {
	snap := s.State.Snapshot()
	stopName, resumeName := s.bindings()
	out := CapabilitiesOut{
		Elevated: platform.Elevated(),
		Capture: CaptureCaps{
			Backend:  "dxgi",
			Fallback: "gdi",
			API:      "IDXGIOutputDuplication, with BitBlt/PrintWindow as the fallback",
			Hooking:  false,
			Injects:  false,
			Notes: "Frames are read with the OS capture APIs only. Nothing is injected into another process, " +
				"no global hook is installed, and no other process's input passes through this one. " +
				"backend=auto tries Desktop Duplication first and falls back to GDI whenever duplication returns an " +
				"empty frame, which is what happens with a fullscreen game: duplication sees only what DWM composited, " +
				"while GDI reads the display surface. The UAC secure desktop and a locked session cannot be captured " +
				"by either — that is a Windows boundary, not a bug.",
		},
		Hotkey: HotkeyCaps{
			Stop:   stopName,
			Resume: resumeName,
			Method: "RegisterHotKey",
			// The point of the whole design, stated where a model will read it.
			AICanClearStop: false,
		},
		Input: InputCaps{
			Method: "SendInput",
			Elevation: ElevationCaps{
				Elevated:               platform.Elevated(),
				ReachesElevatedTargets: platform.Elevated(),
				Note: "Windows UIPI discards input injected by a lower-integrity process into a " +
					"higher-integrity window, and it does so silently: SendInput reports the events as " +
					"inserted and they disappear on delivery, so a click that did nothing looks exactly " +
					"like a click that worked. A game with an anti-cheat driver, or any app started with " +
					"\"Run as administrator\", is normally elevated. If clicks and keys have no effect on " +
					"such a target, run this server as administrator too (elevated=true above). " +
					"Screenshots are unaffected: reading the screen is not subject to UIPI.",
			},
		},
		HooksInstalled: []string{},
		Tools: []string{
			"screenshot", "list_monitors", "get_cursor",
			"mouse_move", "mouse_move_relative", "mouse_click", "mouse_drag", "mouse_scroll",
			"mouse_down", "mouse_up",
			"type_text", "press_key", "key_down", "key_up", "keys_held",
			"alt_tab", "script_run", "script_status", "script_abort",
			"emergency_status", "emergency_resume", "capabilities", "unexpected_inputs",
			"list_windows", "screenshot_window",
			"script_save", "script_list", "script_get", "script_delete", "script_frames",
			"update_check", "update_apply",
		},
		ReadOnlyTools: []string{"screenshot", "list_monitors", "get_cursor", "keys_held", "script_status", "emergency_status", "capabilities", "unexpected_inputs", "list_windows", "screenshot_window", "script_list", "script_get", "script_frames", "update_check"},
		Limits: LimitsCaps{
			CapturesUAC:            false,
			CapturesFullscreenApps: "gdi-fallback",
			UIATree:                false,
			RecordsVideo:           false,
			MultiMachine:           false,
		},
		Emergency: EmergencyCaps{
			Engaged:      snap.Stopped,
			RefusedTools: []string{"mouse_move", "mouse_move_relative", "mouse_click", "mouse_drag", "mouse_scroll", "mouse_down", "type_text", "press_key", "key_down", "script_run", "update_apply"},
			AllowedTools: []string{"screenshot", "list_monitors", "get_cursor", "key_up", "keys_held", "mouse_up", "script_status", "script_abort", "emergency_status", "emergency_resume", "capabilities", "unexpected_inputs", "list_windows", "screenshot_window", "script_list", "script_get", "script_frames", "update_check"},
			MixedTools: map[string]string{
				"alt_tab": "action=open and action=next are refused while stopped, because they change what the next keypress does; " +
					"action=commit and action=cancel are allowed, because releasing Alt is the safe direction and a stuck Alt turns " +
					"every later key into a shortcut",
			},
			ReleasesHeldKeys:     true,
			InterruptGranularity: fmt.Sprintf("before each input event batch; a long type_text is sent in chunks of %d characters so the stop is re-checked between them", MaxTextChunk),
		},
	}
	return nil, out, nil
}

// ---- emergency ----

// EmergencyStatusIn has no parameters.
type EmergencyStatusIn struct{}

// EmergencyStatusOut reports the stop.
type EmergencyStatusOut struct {
	Stopped      bool   `json:"stopped"`
	Hotkey       string `json:"hotkey"`
	ResumeHotkey string `json:"resume_hotkey"`
	Since        string `json:"since,omitempty"`
	Source       string `json:"source,omitempty"`
	Stops        uint64 `json:"stops"`
	Resumes      uint64 `json:"resumes"`
	// HowToResume restates the only path out.
	HowToResume string `json:"how_to_resume"`
}

// EmergencyStatus reports the stop state.
func (s *Server) EmergencyStatus(_ context.Context, _ *mcp.CallToolRequest, _ EmergencyStatusIn) (*mcp.CallToolResult, EmergencyStatusOut, error) {
	snap := s.State.Snapshot()
	stopName, resumeName := s.bindings()
	return nil, EmergencyStatusOut{
		Stopped:      snap.Stopped,
		Hotkey:       stopName,
		ResumeHotkey: resumeName,
		Since:        snap.Since,
		Source:       snap.Source,
		Stops:        snap.Stops,
		Resumes:      snap.Resumes,
		HowToResume:  fmt.Sprintf("Only a person at the keyboard can clear this: press %s. There is no tool that does it.", resumeName),
	}, nil
}

// EmergencyResumeIn has no parameters.
type EmergencyResumeIn struct{}

// EmergencyResumeOut is never returned successfully.
type EmergencyResumeOut struct{}

// EmergencyResume always refuses.
//
// This is the one place where the AI is deliberately given no authority. If it
// could clear the stop, the stop would be useless in the only scenario it exists
// for — the AI doing something wrong — so the refusal is a feature and the error
// message says how a person clears it instead.
func (s *Server) EmergencyResume(_ context.Context, _ *mcp.CallToolRequest, _ EmergencyResumeIn) (*mcp.CallToolResult, EmergencyResumeOut, error) {
	err := s.State.DenyAIResume()
	s.Logf("emergency_resume refused (ai attempt)")
	_, resumeName := s.bindings()
	return nil, EmergencyResumeOut{}, fmt.Errorf("%w Press %s at the keyboard.", err, resumeName)
}

// JSON renders a value as indented JSON, for the -capabilities flag.
func JSON(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b)
}
