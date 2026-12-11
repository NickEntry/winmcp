# WinMCP

给 AI 看画面、动鼠标键盘的 Windows MCP 服务器，**带全局急停**，**不装任何钩子**。

单文件 exe，无运行时依赖，无 node。

## 它做什么

12 个 MCP 工具，截图以 PNG 直接进模型的视觉上下文：

| 工具 | 作用 | 急停时 |
|---|---|---|
| `screenshot` | 截一块屏，返回 `image/png` 内容块 + 坐标说明（可选 `show_cursor` 画光标、`grid` 叠坐标网格） | 可用 |
| `list_monitors` | 显示器列表（位置、像素尺寸、DPI 缩放、工作区） | 可用 |
| `get_cursor` | 光标位置，同时给物理像素和截图坐标 | 可用 |
| `mouse_move` | 移动 | 拒绝 |
| `mouse_move_relative` | 按位移移动，3D 游戏转视角只能用它 | 拒绝 |
| `mouse_click` | 点击；给坐标=移动后点，不给=原地点击 | 拒绝 |
| `mouse_down` / `mouse_up` | 按住/松开鼠标键（蓄力、持续攻击） | 拒绝 / **允许** |
| `mouse_drag` | 按下、分步移动、松开 | 拒绝 |
| `mouse_scroll` | 滚轮，正数向上 | 拒绝 |
| `type_text` | 任意文字（Unicode，中文/emoji 都可以） | 拒绝 |
| `press_key` | 一个组合键，如 `ctrl+shift+esc` | 拒绝 |
| `key_down` | 按住不放（走路、加速这类） | 拒绝 |
| `key_up` | 松开 | **允许**（松手是安全方向） |
| `keys_held` | 当前按着哪些键、各多久 | 可用 |
| `alt_tab` | 仿人切换窗口：按住 Alt → 看 → 再按 Tab → 松 Alt | 部分（松手允许） |
| `script_run` | 一次提交一串动作，后台执行 | 拒绝 |
| `script_status` | 脚本进度 / 上一个脚本怎么结束的 | 可用 |
| `script_abort` | 中止脚本并松开它按住的键 | 可用 |
| `emergency_status` | 急停状态与计数 | 可用 |
| `emergency_resume` | **永远返回错误** | 可用（但只报错） |
| `capabilities` | 机器可读的能力声明 | 可用 |

## 急停

默认按键：

- `Ctrl+Alt+Pause` — 急停
- `Ctrl+Alt+Home` — 解除

三条硬规则：

1. **AI 解不开。** `emergency_resume` 工具只返回错误，不改变状态。
2. **`press_key` 不许合成这两个按键。** 这条是必须的：`RegisterHotKey` 对注入的按键同样会触发，不拦的话 AI 调 `press_key("ctrl+alt+home")` 就把急停解了。拦的是**当前生效的**按键，改按键后拦截跟着走。
3. **急停会自动松开所有按住的键。** `key_down` 之后按急停，不会出现「W 还按着、角色一直走」。松手动作在状态置位之后同步执行，所以任何写操作在松手之前就已经被拒。

4. **只读工具不受急停影响**，人还能看到 AI 停在哪一步。

急停生效时，正在进行的输入会在**下一批 SendInput 之前**中断。`type_text` 按 64 字符分块发送，每块前重查一次，所以长文本也会被打断。

## 控制面板

默认开在 `http://127.0.0.1:8790`，能做：

- 看状态（运行中 / 已急停、次数、来源）
- 一键急停 / 解除
- 改两个按键，边打边校验（是否可解析、是否和另一个撞车）
- 改截图默认值（最长边、后端）
- 保存即生效，**不用重启**——热键重新绑定、MCP 会话不断

只绑回环地址。这个面板能急停、能改配置，绑到网络上等于把急停按钮交出去，所以 `ui.listen` 填非回环地址会被直接拒绝。

## 配置

默认读 exe 同目录的 `winmcp.json`，不存在就写一份出来：

```json
{
  "stop_hotkey": "ctrl+alt+pause",
  "resume_hotkey": "ctrl+alt+home",
  "screenshot": {
    "downscale": 1280,
    "backend": "auto",
    "monitor_index": -1
  },
  "mcp": {
    "enabled": true,
    "listen": "127.0.0.1:8791",
    "path": "/mcp",
    "token": "首次启动自动生成"
  },
  "ui": {
    "enabled": true,
    "listen": "127.0.0.1:8790"
  },
  "log_file": ""
}
```

手改这个文件也行，服务每秒看一次，变了就重载。改坏了不会被采用，日志里会说一句，运行中的配置保持不动。

命令行可以临时覆盖（不写回文件）：

```
winmcp.exe -config D:\winmcp.json -stop-hotkey ctrl+alt+f12 -resume-hotkey ctrl+alt+f11
winmcp.exe -no-panel
winmcp.exe -capabilities     # 打印能力声明，退出
winmcp.exe -resident         # 只跑面板和热键，不接客户端
```

## 两种启动方式

**客户端拉起**（正常用法）：MCP 客户端把它的 stdin 接成管道，协议走那条管道。

**自己双击**：stdin 是控制台，没有客户端。这时程序**不会**去读协议，而是进入常驻模式——控制面板 + 热键，窗口留着，按 Ctrl+C 退出。它会把面板地址和两个按键打印出来。

这是修过的一个问题：原来双击会去读 stdin，读到就退出，窗口一闪就没了，看着像"生成完配置就死了"。

强制指定：

```
winmcp.exe -stdio      # 即使在终端里也走 stdio 协议（给脚本用）
winmcp.exe -resident   # 即使没有客户端也只跑面板和热键
```

启动失败时窗口会停住等你按回车，不再一闪而过。

## 网络连接（Streamable HTTP）

除了 stdio，还有一个 HTTP 端点，局域网里的客户端可以直接填 URL 连上来。

默认只监听本机：`http://127.0.0.1:8791/mcp`。

要局域网连，把 `mcp.listen` 改成 `0.0.0.0:8791`（或在控制面板里改），然后重启一次服务。

### 令牌

**改成非回环地址就必须有令牌，没有就拒绝启动。** 这是硬规则，不是提示——能连上这个端点的人可以看你的屏幕、动你的鼠标。

令牌在第一次启动时自动生成，写进 `winmcp.json`。不用自己想。

重新生成：

```
winmcp.exe -new-token          # 打印新令牌并写入配置
```

或者在控制面板里点「重新生成令牌」。轮换之后旧令牌立即失效，已经在连的客户端会掉线，需要重新填。

### 客户端怎么填

URL 加一个 Bearer 头：

```
http://192.168.1.10:8791/mcp
Authorization: Bearer 你的令牌
```

有的客户端只能填 URL、不能加请求头，那就把令牌放进查询参数：

```
http://192.168.1.10:8791/mcp?token=你的令牌
```

这种方式令牌会留在日志和浏览历史里，能加头就尽量加头。

面板上的「复制连接信息」会把这两种格式一起放进剪贴板。

### 令牌放在哪

三个位置都认：`Authorization: Bearer <令牌>`、`X-WinMCP-Token`、`?token=`。

### 换地址或换令牌之后

端点会自动重启，不用重启整个程序。已经连着的客户端会断，重连即可。

### 安全边界

- **控制面板永远只绑回环**，没有例外。它能急停、能改配置、能轮换令牌，放到网络上等于把这些交出去。
- **MCP 端点可以有令牌地放到局域网**，因为它的用途就是被远程连。
- **急停仍然只能由人解除**：`emergency_resume` 照样只报错，`press_key` 照样不许合成急停按键。远程客户端也绕不过去。
- 令牌比较是定长时间的，不能靠响应时间一个字符一个字符地试出来。
- 建议再加一条防火墙规则，只放行你信任的网段。

## 如果客户端不把图片交给模型

有些 MCP 客户端只把工具返回的**文本**交给模型，`image` 内容块被丢掉——这时模型看得到「调用成功」，
看不到画面。服务端这边格式是对的（`image/png`，原始字节，没有二次 base64），问题在客户端。

绕开的办法是：自己在能访问目标的那台机器上调用一次 `screenshot`，把 PNG 落成本地文件，
再交给那个环境的看图工具。NE 的 `NE-Mix-Skill-V2` 里有个 `scripts/win_grab.py` 做这件事，
自带 MCP 握手和截图清理。

## 移动得像个人

`mouse_move` 和 `mouse_click` 可以走得不那么像机器：

```
mouse_move(x=800, y=400, jitter=2.5, duration_ms=300)
```

- `jitter`：路径上的横向抖动，单位像素。**建议 2~3**——足以让轨迹不是一条直线，小到不影响命中。
- `duration_ms`：把移动摊到这么多毫秒，缓入缓出。**建议 250~450**。

**落点默认就带扰动**：`landing_jitter` 默认 3 像素——人手点东西本来就落不到同一个像素上，这个散布是「不像机器」的主要来源，绝大多数 UI 都按这个容差设计的。落在目标 3 像素半径内算打中。

要精确落到那个像素，传 `landing_jitter=0`。实际误差是**读回光标实测的**，放在返回值的 `landing_error_px` 里，不是估的。

这条路是我在 `internal/humanize` 里用纯函数生成的，两个性质有测试断言：首点等于起点、末点等于目标；抖动幅度随移动距离缩放，3 像素的短距离不会被抖动吃掉。

## 3D 游戏：锁定的指针

全屏 3D 游戏会把指针抢走——光标藏起来，它读的是「鼠标往右移了 30 像素」，不是「光标在屏幕第 800 像素」。所以：

- **不要用坐标点击**。绝对定位在这种场合要么无效，要么把视角拖偏。
- 要攻击/交互，用**不带 x/y 的 `mouse_click`**，在原地按下松开，不动指针。
- 要转视角，用 **`mouse_move_relative(dx, dy)`**。`steps` 拆几段让转动更平滑。
- 游戏漏点的时候加 `hold_ms: 30~80`——它按帧轮询输入，同一瞬间的 down+up 可能正好落在两帧之间，根本没被看见。
- 要看住某个画面（`get_cursor`）在这种场合没有意义，`show_cursor` 也看不到游戏自己画的光标。

顺带：原神里按住 Alt 会放开光标，但正常玩家不会那么做，他们按 F1/F2 那种快捷键。所以别指望「切个模式就能用坐标」——按锁定指针来设计。

## 窗口切换与脚本

`alt_tab` 按人的方式操作切换器：**按住 Alt 不放 → 按一次 Tab 唤出 → 停下来截图 → 决定再按几次 → 松 Alt 才真正切过去**。拆成多次调用是必须的，切换器只在 Alt 按住时可见，一次做完等于盲选。

```
alt_tab(action="open")                              # Alt+Tab，切换器出现
screenshot                                           # 看高亮的是哪个、数出要按几次
alt_tab(action="next", times=2, commit=true)         # 走两格并松 Alt，一次到位
```

想再确认一次的话，`next` 不带 `commit`，看过之后再 `commit`。按过头了用 `reverse=true`（Alt+Shift+Tab）退回来，不用绕一整圈。

急停会自动松开 Alt——Alt 卡在按下状态时，之后每一次按键都会变成快捷键。

`script_run` 一次提交一串动作，后台跑：`move` / `click` / `drag` / `scroll` / `type` / `key` / `key_down` / `key_up` / `wait`。校验在开跑前一次做完，每步执行前重查急停，同一时间只允许一个脚本，用 `script_status` 看进度、`script_abort` 停下。中止会松开脚本按住的所有键。

脚本里的坐标一律是**物理屏幕像素**，不是截图像素——脚本要可重复，就不能依赖某次截图的缩放。

## 客户端配置

Claude Desktop / 任何 MCP 客户端，stdio 方式：

```json
stdio 方式：

```json
{
  "mcpServers": {
    "winmcp": {
      "command": "C:\\path\\to\\winmcp.exe",
      "args": []
    }
  }
}
```

或者用 HTTP 方式（见上一节）：URL 填 `http://<ip>:8791/mcp`，请求头带 Bearer 令牌。

## 能力与限制

**捕获**：DXGI Desktop Duplication 为主（`IDXGIOutputDuplication`），GDI `BitBlt` 兜底。降采样在 Go 里做，不是在捕获里做——因为 DXGI 不能缩放，要求它缩放就等于强制降到 GDI，而 GDI 恰恰拍不到硬件加速窗口。

**不装钩子。** 没有 `SetWindowsHookEx`，没有 DLL 注入，不读别的进程内存。`capabilities` 里的 `hooks_installed` 是空数组。

**拍不到的东西**，这些是 Windows 的边界，不是 bug：

- UAC 安全桌面
- 独占全屏游戏
- 锁屏 / 未登录的会话
- 服务或 session 0 进程（没有交互桌面）

拍成一片纯色时，`screenshot` 会带一条 warning，别照着那张图点。

**坐标**：截图返回的图上的坐标就是鼠标工具要的坐标，直接传回来，别自己换算。要精确数字就开 `grid=true`——客户端很可能把图缩放了再显示，凭肉眼估的坐标属于那个显示尺寸，不是图像真实像素。换算规则是「模型像素的左上角落在哪个物理像素」——这样 2 倍缩小时原点不会偏 1 像素。想直接给物理像素就传 `coord_space="screen"`。

**DPI**：进程按 per-monitor v2 声明，150% / 200% 缩放下坐标仍然对。

**权限**：Windows 有一条规则叫 UIPI——低权限进程注入的输入，高权限窗口会**静默丢弃**，`SendInput` 照样报成功，东西却没了。原神这类带反作弊的进程通常以管理员运行，所以 winmcp **也必须以管理员运行**，否则截图正常、点击无效，而且没有任何报错。`capabilities` 里的 `elevated` 会如实回报。

**日志**：只记动作类型、坐标和目标窗口，**不记输入的文本**。日志默认关闭，`log_file` 给了路径才写。

## 从源码构建

需要 Go 1.27.5。

```bash
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 \
  go build -trimpath -ldflags "-s -w -X main.version=0.2.0" -o winmcp.exe .
```

产物只静态依赖 `kernel32.dll`；`user32`、`gdi32`、`dxgi`、`d3d11` 都是运行时惰性加载。

## 许可证

本项目代码用 **MIT**（见 [LICENSE](LICENSE)）。

但单文件 exe 是静态链接的，Go 标准库和下面的第三方模块都编进了二进制：

| 模块 | 许可证 |
|---|---|
| `github.com/modelcontextprotocol/go-sdk` | Apache-2.0 |
| `github.com/go-mswin/screencapture`、`win32` | BSD-3-Clause |
| `github.com/google/jsonschema-go`、`segmentio/asm`、`segmentio/encoding` | MIT |
| `github.com/yosida95/uritemplate/v3`、`golang.org/x/*` | BSD-3-Clause |

没有 GPL / LGPL / AGPL 这类传染性许可证，所以自己的代码取 MIT 没有问题。但 Apache-2.0 §4(a) 要求把许可证副本随分发一起给出，MIT 和 BSD 要求保留版权声明——**这些义务随二进制走，不只是随源码走**。

完整声明和全文在 [THIRD-PARTY-LICENSES.md](THIRD-PARTY-LICENSES.md)，由 `scripts/gen-third-party-licenses.sh` 从 `go list -deps` 生成。加了依赖之后重跑一次，别手改——那份文件唯一的价值就是准确。

## 测试

```bash
go test ./...                      # 纯逻辑层，任何平台都能跑
GOOS=windows go vet ./...          # Windows 侧编译检查
```

跑得起来的证据在这一层：坐标映射（含 2 倍缩放的像素对齐）、按键解析与回读、急停状态机（并发 400 次停止/解除）、配置校验（非回环地址被拒）、管理器重绑（失败即锁死急停）、控制面板（跨站请求被拒、改按键即时生效）、以及一次真实的 MCP 协议端到端（`tools/list`、图片块、急停拒绝、`press_key` 拦截、schema 校验）。

**没有在本机验证过的**：真机上的 DXGI 捕获、SendInput 的落点精度、`RegisterHotKey` 在长时间运行下的稳定性、150% DPI 下的实际误差。这些需要一台 Windows 机器，代码里的路径是对的，但没有跑过。
