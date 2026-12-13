//go:build windows

package platform

import (
	"context"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"

	"github.com/go-mswin/screencapture"

	"winmcp/internal/coord"
	"winmcp/internal/keyspec"
)

// desktop is the Windows implementation of [Desktop].
type desktop struct {
	mu sync.Mutex
	// streams caches live capture streams per (monitor, backend) so repeated
	// screenshots do not pay for device creation every time.
	streams map[streamKey]*screencapture.Stream
	// sawContent records which streams have ever delivered a frame with more than
	// one colour in it. See captureOnce for why that matters.
	sawContent map[streamKey]bool
	// dxgiEmptyAt records when duplication last returned a frame with no content on
	// a monitor, so the next "auto" capture can go straight to GDI. It expires — see
	// shouldSkipDXGI — or one fullscreen session would pin the process to GDI.
	dxgiEmptyAt map[int]time.Time
}

type streamKey struct {
	monitor int
	backend screencapture.Backend
}

// New returns the Windows desktop backend.
//
// Every Win32 export this build needs is resolved here, before anything is served.
// A missing or mis-bound function becomes a sentence naming it, instead of a panic
// inside whichever goroutine touched it first.
func New() (Desktop, error) {
	if err := VerifyBindings(); err != nil {
		return nil, err
	}
	return &desktop{
		streams:     map[streamKey]*screencapture.Stream{},
		sawContent:  map[streamKey]bool{},
		dxgiEmptyAt: map[int]time.Time{},
	}, nil
}

// Close releases every live capture stream.
func (d *desktop) Close() error {
	d.mu.Lock()
	streams := d.streams
	d.streams = map[streamKey]*screencapture.Stream{}
	d.mu.Unlock()
	var first error
	for k, s := range streams {
		if err := s.Close(); err != nil && first == nil {
			first = fmt.Errorf("closing capture stream for monitor %d (%s): %w", k.monitor, k.backend, err)
		}
	}
	return first
}

// Monitors lists the displays, primary first.
func (d *desktop) Monitors(ctx context.Context) ([]Monitor, error) {
	ds, err := screencapture.Displays(ctx)
	if err != nil {
		return nil, describeCaptureErr("listing displays", err)
	}
	out := make([]Monitor, 0, len(ds))
	for i, m := range ds {
		out = append(out, Monitor{
			Index:       i,
			Name:        m.DeviceName,
			X:           m.Bounds.X,
			Y:           m.Bounds.Y,
			Width:       m.Bounds.W,
			Height:      m.Bounds.H,
			PixelWidth:  m.PixelWidth,
			PixelHeight: m.PixelHeight,
			DPI:         m.DPI,
			Scale:       m.Scale(),
			Primary:     m.Primary,
			WorkX:       m.Work.X,
			WorkY:       m.Work.Y,
			WorkWidth:   m.Work.W,
			WorkHeight:  m.Work.H,
			Rotation:    m.Rotation.String(),
		})
	}
	return out, nil
}

// parseBackend turns the tool's string into the package's enum. An unknown value
// is an error rather than a silent default, because "backend": "wgx" is a typo
// the caller wants to hear about.
func parseBackend(s string) (screencapture.Backend, error) {
	switch s {
	case "", "auto":
		return screencapture.BackendAuto, nil
	case "dxgi", "duplication":
		return screencapture.BackendDuplication, nil
	case "gdi":
		return screencapture.BackendGDI, nil
	}
	return 0, fmt.Errorf("unknown capture backend %q: use \"auto\", \"dxgi\" or \"gdi\"", s)
}

// backendName maps the enum to the name reported to the model.
func backendName(b screencapture.Backend) Backend {
	switch b {
	case screencapture.BackendDuplication:
		return BackendDuplication
	case screencapture.BackendGDI:
		return BackendGDI
	}
	return BackendNone
}

// describeCaptureErr adds context to a capture failure. The sentinels in
// screencapture already say what went wrong; this says which operation hit it.
func describeCaptureErr(op string, err error) error {
	return fmt.Errorf("%s: %w", op, err)
}

// selectDisplay resolves a monitor index, with a clear error for a stale one.
func selectDisplay(ctx context.Context, index int) (screencapture.Display, int, error) {
	ds, err := screencapture.Displays(ctx)
	if err != nil {
		return screencapture.Display{}, 0, describeCaptureErr("listing displays", err)
	}
	if len(ds) == 0 {
		return screencapture.Display{}, 0, fmt.Errorf("no capturable display: the process has no interactive desktop (a service or a session-0 task cannot capture)")
	}
	if index < 0 {
		// -1 means "the primary".
		for i, m := range ds {
			if m.Primary {
				return m, i, nil
			}
		}
		return ds[0], 0, nil
	}
	if index >= len(ds) {
		return screencapture.Display{}, 0, fmt.Errorf("monitor_index %d is out of range: %d display(s) attached, indices 0..%d", index, len(ds), len(ds)-1)
	}
	return ds[index], index, nil
}

// Capture grabs one monitor.
//
// The backend is chosen in three steps, and the third one is what makes this work
// on a machine running a fullscreen game:
//
//  1. Honour an explicit request. "dxgi" and "gdi" mean what they say.
//  2. With "auto", try Desktop Duplication first: it is change-driven and cheaper.
//  3. If duplication produced a frame with no content in it, try GDI before giving
//     up. Duplication reads what DWM composited, so a fullscreen application whose
//     swapchain sits outside the composition layer comes back black — a black frame
//     is not a failure to duplication, it is a correct picture of an empty
//     composition. GDI's BitBlt reads the display surface instead, which is where
//     the game actually is.
//
// The result reports which backend produced the picture that is being returned, so
// "why is this black" and "why is this sharp" both have an answer in the metadata.
func (d *desktop) Capture(ctx context.Context, req CaptureRequest) (*Shot, error) {
	monitorIndex, maxEdge, showCursor := req.MonitorIndex, req.MaxEdge, req.ShowCursor
	_ = showCursor
	want, err := parseBackend(req.Backend)
	if err != nil {
		return nil, err
	}
	disp, index, err := selectDisplay(ctx, monitorIndex)
	if err != nil {
		return nil, err
	}

	// A monitor that recently produced an empty duplication frame goes straight to
	// GDI: two captures per call is a cost worth paying once, not every time.
	d.mu.Lock()
	emptySince := d.dxgiEmptyAt[index]
	d.mu.Unlock()
	if shouldSkipDXGI(want, emptySince, time.Now()) {
		if s, gerr := d.captureOnce(ctx, disp, index, screencapture.BackendGDI, maxEdge, req.ShowCursor, req.Grid, req.CursorMark, req.CursorZoomRadius, req.CursorZoomScale, req.CursorInsetCorner, req.TileLimit, req.Frame); gerr == nil && !s.Uniform {
			s.Note = "dxgi was returning empty frames on this monitor (a fullscreen application); using gdi"
			return s, nil
		}
	}

	shot, err := d.captureOnce(ctx, disp, index, want, maxEdge, req.ShowCursor, req.Grid, req.CursorMark, req.CursorZoomRadius, req.CursorZoomScale, req.CursorInsetCorner, req.TileLimit, req.Frame)
	if err != nil {
		return nil, err
	}

	// A frame with content from duplication means it is working again, so the
	// remembered skip is dropped; otherwise one fullscreen session would pin this
	// monitor to GDI for the rest of the process's life.
	d.mu.Lock()
	if shouldClearDXGIEmpty(emptySince, shot.Uniform) {
		delete(d.dxgiEmptyAt, index)
	}
	d.mu.Unlock()

	if !shouldRetryWithGDI(want, shot.Uniform) {
		return shot, nil
	}

	// Duplication gave a blank frame. On a machine running a fullscreen game that is
	// the normal outcome, so the fallback runs before the caller ever sees it.
	// Remember it per monitor so the next call does not pay for the blank attempt
	// again; a frame with content clears the memory.
	fallback, ferr := d.captureOnce(ctx, disp, index, screencapture.BackendGDI, maxEdge, req.ShowCursor, req.Grid, req.CursorMark, req.CursorZoomRadius, req.CursorZoomScale, req.CursorInsetCorner, req.TileLimit, req.Frame)
	if ferr != nil {
		// The duplication frame stands; its warning already says the capture may be
		// empty, and the fallback failure is worth reporting alongside it.
		shot.Note = strings.TrimSpace(shot.Note + fmt.Sprintf(
			" (gdi fallback also failed: %v)", ferr))
		return shot, nil
	}
	if fallback.Uniform {
		return shot, nil
	}
	fallback.Note = "dxgi returned an empty frame (a fullscreen application, the secure desktop, or a locked session); fell back to gdi"
	if shouldRememberDXGIEmpty(want, shot.Uniform) {
		d.mu.Lock()
		d.dxgiEmptyAt[index] = time.Now()
		d.mu.Unlock()
	}
	return fallback, nil
}

// captureOnce performs one capture with one backend.
func (d *desktop) captureOnce(ctx context.Context, disp screencapture.Display, index int, want screencapture.Backend, maxEdge int, showCursor, grid bool, cursorMark bool, zoomRadius, zoomScale int, insetCorner string, tileLimit int, withFrame bool) (*Shot, error) {
	// The capture is always taken at the monitor's native pixel size, and the
	// downscale happens in Go afterwards.
	//
	// That is not laziness. Desktop Duplication cannot resample, so asking the
	// stream for a smaller size forces GDI — which is exactly the backend that
	// cannot see hardware-accelerated windows. Downscaling after the fact keeps
	// duplication available, and it is the only arrangement where "downscale a
	// Chrome window and still get pixels" is true.
	opt := screencapture.Options{
		Width:   disp.PixelWidth,
		Height:  disp.PixelHeight,
		FPS:     4,
		Backend: want,
		// Drawing the pointer forces GDI, because duplication delivers the cursor as
		// separate metadata rather than compositing it. That is the right trade for
		// what this is for: proving where the pointer actually is.
		ShowsCursor: showCursor,
	}
	stream, err := d.streamFor(ctx, disp, index, want, opt)
	if err != nil {
		return nil, err
	}

	frame, err := grabFrame(ctx, stream)
	if err != nil {
		// A stream that died is dropped so the next call rebuilds it; keeping a
		// broken one turns one failure into every failure.
		d.dropStream(index, want)
		return nil, err
	}

	img, err := frame.NRGBAOpaque()
	if err != nil {
		return nil, fmt.Errorf("converting the captured frame to an image: %w", err)
	}
	uniform := isUniform(img)

	// A brand-new Desktop Duplication stream can hand back one blank frame before
	// DWM has presented anything to it. The ring keeps the newest frame and a still
	// desktop produces nothing new, so that blank frame would be returned forever —
	// a permanently black screenshot on a healthy machine.
	//
	// So a blank frame from a stream that has never produced content is treated as
	// the capture not having started yet: the stream is dropped and rebuilt next
	// time. A blank frame from a stream that HAS produced content is real (a
	// screensaver, a fullscreen black window) and is reported with the warning.
	key := streamKey{monitor: index, backend: want}
	d.mu.Lock()
	hadContent := d.sawContent[key]
	if !uniform {
		d.sawContent[key] = true
	}
	d.mu.Unlock()
	if uniform && !hadContent {
		defer d.dropStream(index, want)
	}

	var out image.Image = img
	// When a frame will be added, the picture itself must be scaled to leave room for
	// it. Scaling to maxEdge and then adding a margin produces an image LARGER than the
	// caller asked for — 1334x790 for a 1280 request — and a client that caps image size
	// then shrinks it again, costing the detail the scale was chosen to keep.
	innerEdge := maxEdge
	if withFrame && innerEdge > 0 {
		innerEdge = maxEdge - FrameWidth - FrameHeight
		// If the margin would leave nothing, drop it rather than produce a 1px picture.
		if innerEdge < 64 {
			innerEdge = 64
		}
	}
	if innerEdge > 0 {
		out = downscale(img, innerEdge)
	}
	// The grid is drawn AFTER the downscale, so its labels are in the coordinate space
	// of the image that is actually being returned. Drawing it before would label a
	// 1920-wide picture with numbers the caller then uses against a 1280-wide one.
	if grid {
		out = DrawGrid(out, 0)
	}

	note := stream.Note()
	actual := backendName(stream.Backend())
	if want != screencapture.BackendAuto && actual != backendName(want) {
		note = fmt.Sprintf("requested %s but %s ran", backendName(want), actual)
	}

	// The frame goes on before the plan is built, because it changes the delivered
	// image's size and the plan has to describe the image that actually arrives.
	// PadX/PadY carry the margin into the plan, so a coordinate read off the framed
	// picture still maps to the right screen pixel.
	// Tiling happens BEFORE the frame, and the two are refused together by the caller.
	//
	// Splitting a framed picture cuts the rulers and the status line into different
	// pieces: each tile then carries a fragment of a margin whose numbers describe the
	// whole picture. There is no way to read that back. The tool layer refuses the
	// combination outright rather than producing pieces nobody can interpret.
	var tiles []Tile
	if tileLimit > 0 {
		if t := Split(out, tileLimit); len(t) > 1 {
			tiles = t
		}
	}

	var framedPadX, framedPadY int
	pictureW, pictureH := out.Bounds().Dx(), out.Bounds().Dy()
	if withFrame {
		// The plan is not available yet at this point, so the cursor is converted with
		// the same arithmetic the plan will use: the PICTURE's size, never the canvas's.
		pw, ph := pictureW, pictureH
		spec := FrameSpec{}
		if cur, cerr := d.Cursor(ctx); cerr == nil {
			fx := float64(pw) / float64(disp.PixelWidth)
			fy := float64(ph) / float64(disp.PixelHeight)
			spec.HasCursor = true
			spec.CursorX = int(float64(cur.X-disp.Bounds.X)*fx + 0.5)
			spec.CursorY = int(float64(cur.Y-disp.Bounds.Y)*fy + 0.5)
			spec.CursorVisible = cur.Visible
		}
		spec.Lines = []string{fmt.Sprintf("%dx%d  %s", pw, ph, actual)}
		framed := Frame(out, spec)
		out = framed.Image
		framedPadX, framedPadY = framed.PadX, framed.PadY
	}

	// The plan is built from the PICTURE's size, not the framed image's.
	//
	// FX and FY are model pixels per physical pixel, and they are derived from how much
	// the screen was shrunk. The margin is not part of that shrink, so including it
	// changes the factor and moves every reported coordinate. The first two attempts at
	// this bug both came from building the plan after the frame went on: the plan then
	// describes the canvas rather than the picture inside it.
	//
	// pictureW/H are captured before framing for exactly this reason.
	plan, err := PlanForShot(index, disp.DeviceName,
		coord.Rect{X: disp.Bounds.X, Y: disp.Bounds.Y, W: disp.Bounds.W, H: disp.Bounds.H},
		disp.PixelWidth, disp.PixelHeight, pictureW, pictureH, framedPadX, framedPadY)
	if err != nil {
		return nil, err
	}

	// The cursor mark goes last, on top of the grid, and it does not influence which
	// backend ran: the position comes from GetCursorPos and the drawing happens here.
	// That is the whole reason it exists — asking the capture for the cursor would
	// force GDI, which is the backend that cannot see a hardware-accelerated fullscreen
	// game, and the picture is worth more than the arrow.
	//
	// It is drawn after the plan is built so the screen-to-image conversion uses the
	// plan derived from the image actually being returned. Doing it earlier meant
	// converting with a plan that did not exist yet.
	// The pointer is READ, never drawn, when the zoom travels separately.
	//
	// A mark on the full picture is a mark on top of something. The corner is not the
	// problem — the crosshair itself sits on the exact pixel the model is trying to
	// inspect, and a coordinate label sits on top of whatever was in that corner. On a
	// real client the label landed on the game's own version string. Since the second
	// image exists precisely to show the pointer in detail, the first one does not need
	// to point at it at all: a standard, unmodified screenshot is worth more than an
	// annotated one that may hide the thing being looked for.
	//
	// The pasted-inset modes (br/bl/tr/tl) still draw, because a caller choosing one is
	// explicitly asking for a single annotated picture.
	var cursor *Cursor
	var zoomImg image.Image
	if cursorMark {
		if cur, cerr := d.Cursor(ctx); cerr == nil {
			cursor = &cur
			mfx, mfy := plan.ScreenToModel(cur.X, cur.Y)
			mx, my := int(mfx+0.5), int(mfy+0.5)
			zoom := 2
			if zoomScale > 0 {
				zoom = zoomScale
			}
			if insetCorner == "separate" {
				if zoomRadius > 0 && zoom > 0 {
					zoomImg = ZoomCrop(out, mx, my, zoomRadius, zoom)
				}
			} else if insetCorner != "none" {
				out = DrawCursorMark(out, CursorMark{
					X:           mx,
					Y:           my,
					Visible:     cur.Visible,
					ZoomRadius:  zoomRadius,
					ZoomScale:   zoom,
					InsetCorner: insetCorner,
				})
			}
		}
	}

	return &Shot{
		Image:        out,
		Width:        out.Bounds().Dx(),
		Height:       out.Bounds().Dy(),
		MonitorIndex: index,
		MonitorName:  disp.DeviceName,
		Bounds:       [4]int{disp.Bounds.X, disp.Bounds.Y, disp.Bounds.W, disp.Bounds.H},
		NativeWidth:  disp.PixelWidth,
		NativeHeight: disp.PixelHeight,
		Backend:      actual,
		Note:         note,
		Uniform:      uniform,
		CapturedAt:   time.Now().Format(time.RFC3339),
		Plan:         plan,
		Cursor:       cursor,
		Zoom:         zoomImg,
		Tiles:        tiles,
	}, nil
}

// streamFor returns a cached stream, creating one when the cache is empty or the
// requested size changed (a resolution change, or a different downscale).
func (d *desktop) streamFor(ctx context.Context, disp screencapture.Display, index int, want screencapture.Backend, opt screencapture.Options) (*screencapture.Stream, error) {
	key := streamKey{monitor: index, backend: want}
	d.mu.Lock()
	if s, ok := d.streams[key]; ok {
		o := s.Options()
		if o.Width == opt.Width && o.Height == opt.Height && s.Err() == nil {
			d.mu.Unlock()
			return s, nil
		}
	}
	d.mu.Unlock()

	// Close the stale one before replacing it so OS handles are not leaked
	// across a resolution change.
	d.dropStream(index, want)

	stream, err := screencapture.CaptureDisplay(ctx, disp, opt)
	if err != nil {
		return nil, describeCaptureErr("starting the capture stream", err)
	}
	d.mu.Lock()
	d.streams[key] = stream
	d.mu.Unlock()
	return stream, nil
}

// dropStream closes and forgets a cached stream, along with what it had proved about
// itself.
func (d *desktop) dropStream(index int, want screencapture.Backend) {
	d.mu.Lock()
	key := streamKey{monitor: index, backend: want}
	s, ok := d.streams[key]
	delete(d.streams, key)
	delete(d.sawContent, key)
	d.mu.Unlock()
	if ok && s != nil {
		s.Close()
	}
}

// grabFrame returns the next usable frame.
//
// With Desktop Duplication a still desktop legitimately produces nothing, so the
// last published frame is used when the wait times out. On a brand-new stream
// there is no last frame, which is why the wait gets a real deadline before a
// failure is reported: "nothing changed" and "capture never worked" must not come
// back as the same thing.
func grabFrame(ctx context.Context, stream *screencapture.Stream) (screencapture.Frame, error) {
	if f, fresh := stream.Frame(); fresh && f.Valid() {
		return f, nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if f, err := stream.WaitFrame(waitCtx); err == nil {
		return f, nil
	}
	// Timed out: fall back to whatever is published, which on a live stream is
	// the current desktop.
	if last, _ := stream.Frame(); last.Valid() {
		return last, nil
	}
	if cerr := stream.Err(); cerr != nil {
		return screencapture.Frame{}, fmt.Errorf("capture failed: %w", cerr)
	}
	return screencapture.Frame{}, fmt.Errorf("no frame arrived within %s on a stream that has never delivered one", 1500*time.Millisecond)
}

// Cursor reads the pointer position.
func (d *desktop) Cursor(context.Context) (Cursor, error) {
	x, y, err := cursorPos()
	if err != nil {
		return Cursor{}, err
	}
	c := Cursor{X: x, Y: y}
	// CURSORINFO is a read. It answers two questions the position alone cannot: is the
	// cursor showing, and has the system suppressed it. Both matter for interpreting a
	// screenshot, and neither can be answered by looking at the pixels — a capture
	// never contains the pointer unless it was forced through GDI.
	if vis, sup, ok := cursorState(); ok {
		c.Visible = vis
		c.Suppressed = sup
	} else {
		// No answer from the system: assume showing, which is the common case, rather
		// than claiming the pointer is hidden and sending a reader hunting for it.
		c.Visible = true
	}
	// Two separate answers, because they mean different things.
	c.Centred = looksCaptured(x, y)
	if r, ok := clipCursor(); ok {
		// Compare against the desktop: a clip equal to the whole screen is no clip.
		scr := screenRect()
		if r.Left > scr.Left || r.Top > scr.Top || r.Right < scr.Right || r.Bottom < scr.Bottom {
			c.Clipped = true
			c.ClipX = int(r.Left)
			c.ClipY = int(r.Top)
			c.ClipW = int(r.Right - r.Left)
			c.ClipH = int(r.Bottom - r.Top)
		}
	}
	return c, nil
}

// absolute converts a virtual-screen point to SendInput's 0..65535 space.
func absolute(x, y int) (int32, int32) {
	vx, vy, vw, vh := virtualScreen()
	return coord.ScreenToAbsolute(x, y, coord.Rect{X: vx, Y: vy, W: vw, H: vh})
}

// moveEvent builds a MOUSEEVENTF_ABSOLUTE move over the whole virtual desktop.
// Without MOUSEEVENTF_VIRTUALDESK the coordinates are relative to the primary
// monitor only, and every click on a second screen lands somewhere else.
func moveEvent(x, y int) winInput {
	ax, ay := absolute(x, y)
	var in winInput
	in.setMouse(winMouseInput{
		Dx:    ax,
		Dy:    ay,
		Flags: mouseMove | mouseAbsolute | mouseVirtualDesk,
	})
	return in
}

// MoveTo moves the pointer to a virtual-screen pixel.
func (d *desktop) MoveTo(_ context.Context, x, y int) error {
	return sendInputs([]winInput{moveEvent(x, y)})
}

// MoveRelative moves the pointer by a delta.
//
// No MOUSEEVENTF_ABSOLUTE and no VIRTUALDESK: this is a plain relative move, which is
// what a hand does and what an application that captured the pointer is listening for.
// The movement is split into `steps` events because a single jump of several hundred
// pixels is often read as one enormous flick of the wrist — many games accumulate raw
// deltas per frame, and one event per frame turns a smooth pan into a snap.
func (d *desktop) MoveRelative(_ context.Context, dx, dy int, steps int) error {
	if dx == 0 && dy == 0 {
		return fmt.Errorf("dx and dy are both 0, which would move nothing")
	}
	if steps <= 0 {
		steps = 1
	}
	if steps > 64 {
		steps = 64
	}
	// The remainder is spread over the steps so the total lands exactly on dx,dy: integer
	// division alone would quietly lose up to steps-1 pixels per axis.
	events := make([]winInput, 0, steps)
	sentX, sentY := 0, 0
	for i := 1; i <= steps; i++ {
		tx := dx * i / steps
		ty := dy * i / steps
		var in winInput
		in.setMouse(winMouseInput{Dx: int32(tx - sentX), Dy: int32(ty - sentY), Flags: mouseMove})
		events = append(events, in)
		sentX, sentY = tx, ty
	}
	return sendInputs(events)
}

// MouseDown presses a button where the pointer already is.
func (d *desktop) MouseDown(_ context.Context, button MouseButton) error {
	down, _, err := buttonFlags(button)
	if err != nil {
		return err
	}
	var in winInput
	in.setMouse(winMouseInput{Flags: down})
	return sendInputs([]winInput{in})
}

// MouseUp releases a button where the pointer already is.
func (d *desktop) MouseUp(_ context.Context, button MouseButton) error {
	_, up, err := buttonFlags(button)
	if err != nil {
		return err
	}
	var in winInput
	in.setMouse(winMouseInput{Flags: up})
	return sendInputs([]winInput{in})
}

// buttonFlags returns the down and up flags for a button.
func buttonFlags(b MouseButton) (down, up uint32, err error) {
	switch b {
	case ButtonLeft, "":
		return mouseLeftDown, mouseLeftUp, nil
	case ButtonRight:
		return mouseRightDown, mouseRightUp, nil
	case ButtonMiddle:
		return mouseMiddleDown, mouseMiddleUp, nil
	}
	return 0, 0, fmt.Errorf("unknown mouse button %q: use \"left\", \"right\" or \"middle\"", b)
}

// ClickHold is how long the button stays down between press and release.
//
// This is not politeness. A frame-driven application — a game, most obviously —
// polls input once per frame and only sees the state at that moment. Sending the
// press and the release in the same SendInput batch means the button is down and up
// again before the next frame, so the application sees "not pressed" at every
// sample and registers no click at all. A desktop app does not care, because it
// reads a message queue where both events are still there.
//
// 40 ms is two to three frames at 60 Hz: long enough to be seen, short enough not to
// feel like a long press.
const ClickHold = 40 * time.Millisecond

// ClickAt moves and clicks.
//
// The move is sent first and alone, so the click cannot land at a position the
// pointer has not reached yet — splitting them is the classic "clicked the previous
// location" bug on a loaded machine. Then each click is press, hold, release, as
// separate batches.
func (d *desktop) ClickAt(ctx context.Context, x, y int, button MouseButton, count int) error {
	down, up, err := buttonFlags(button)
	if err != nil {
		return err
	}
	if count <= 0 {
		count = 1
	}
	if count > 3 {
		return fmt.Errorf("clicks=%d is more than a triple click; call the tool again for repeated clicking", count)
	}
	if err := sendInputs([]winInput{moveEvent(x, y)}); err != nil {
		return err
	}
	for i := 0; i < count; i++ {
		var dn, u winInput
		dn.setMouse(winMouseInput{Flags: down})
		u.setMouse(winMouseInput{Flags: up})
		if err := sendInputs([]winInput{dn}); err != nil {
			return err
		}
		if err := sleepCtx(ctx, ClickHold); err != nil {
			// The button is down. Releasing before returning is not optional: a
			// stuck button turns every later click into a drag.
			_ = sendInputs([]winInput{u})
			return err
		}
		if err := sendInputs([]winInput{u}); err != nil {
			return err
		}
		// A double click needs a gap the application can see as two clicks rather
		// than one long press.
		if i < count-1 {
			if err := sleepCtx(ctx, ClickHold); err != nil {
				return err
			}
		}
	}
	return nil
}

// sleepCtx waits for d, or for the context to end, or for the emergency stop.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// DragFromTo presses at one point, moves in steps, and releases.
//
// The intermediate moves are not decoration: a drag that teleports from start to
// end reads as a click with a stray release to many applications, because they
// never see a button-held-and-moving sequence.
func (d *desktop) DragFromTo(ctx context.Context, fromX, fromY, toX, toY int, button MouseButton, steps int) error {
	down, up, err := buttonFlags(button)
	if err != nil {
		return err
	}
	if steps <= 0 {
		steps = 16
	}
	if steps > 128 {
		steps = 128
	}
	// Each step is its own batch with a gap, for the same reason ClickAt holds the
	// button: a frame-driven application that receives the whole drag in one batch
	// never sees a button-down-and-moving sequence, and reads it as a stray click.
	if err := sendInputs([]winInput{moveEvent(fromX, fromY)}); err != nil {
		return err
	}
	var dn, u winInput
	dn.setMouse(winMouseInput{Flags: down})
	u.setMouse(winMouseInput{Flags: up})
	if err := sendInputs([]winInput{dn}); err != nil {
		return err
	}
	// A short pause after the press, so the application has a frame in which the
	// button is down but nothing has moved yet.
	stepDelay := DragStepDelay
	if steps > 32 {
		// Keep the whole gesture near two seconds regardless of step count.
		stepDelay = (2 * time.Second) / time.Duration(steps)
	}
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		x := fromX + int(float64(toX-fromX)*t+0.5)
		y := fromY + int(float64(toY-fromY)*t+0.5)
		if err := sendInputs([]winInput{moveEvent(x, y)}); err != nil {
			_ = sendInputs([]winInput{u})
			return err
		}
		if err := sleepCtx(ctx, stepDelay); err != nil {
			_ = sendInputs([]winInput{u})
			return err
		}
	}
	if err := sendInputs([]winInput{u}); err != nil {
		return err
	}

	// Check whether the pointer actually ended up where it was asked to go.
	//
	// This is the one failure mode this call cannot detect from SendInput's return: an
	// application that has captured the pointer ignores absolute positioning, accepts
	// the press and the release, and reports success — leaving the gesture as a click at
	// wherever the pointer already was. Reading the position afterwards is the only way
	// to tell that apart from a drag that worked, and reporting it is the difference
	// between a caller knowing to try DragRelative and a caller believing a drag happened.
	if cx, cy, cerr := cursorPos(); cerr == nil {
		// Generous: the pointer lands within a few pixels of the target at most, and a
		// small window move or a rounding difference should not be called a failure.
		const tolerance = 4
		if abs(cx-toX) > tolerance || abs(cy-toY) > tolerance {
			return fmt.Errorf("%w: the pointer is at (%d,%d) after dragging to (%d,%d); "+
				"the target likely captured the pointer, which ignores absolute positioning — "+
				"use drag with dx/dy (relative) instead", ErrDragIgnored, cx, cy, toX, toY)
		}
	}
	return nil
}

// DragRelative holds something down, moves by a delta, and releases it.
//
// The delta form exists because DragFromTo cannot work on an application that has
// captured the pointer: that call positions the pointer absolutely, and a captured
// pointer ignores absolute positioning. The press and the release still arrive, so the
// whole gesture degrades into "click where the pointer already is" and reports success.
//
// What is held is a Hold rather than a button, because "drag" is a shape of gesture, not
// a mouse action: one editor turns the camera on the right button, another on the middle,
// and a third might want a keyboard chord held while the pointer moves.
func (d *desktop) DragRelative(ctx context.Context, dx, dy int, hold Hold, steps int) error {
	if hold.Empty() {
		return fmt.Errorf("nothing to hold: give a mouse button or a key chord. A drag with nothing held is a pointer movement — use MoveRelative for that")
	}
	if hold.Button != "" && hold.Keys != "" {
		return fmt.Errorf("give either a button or a key chord, not both: holding a button and a chord at once is a different gesture than either")
	}
	if dx == 0 && dy == 0 {
		return fmt.Errorf("dx and dy are both 0, which would drag nothing")
	}
	if steps <= 0 {
		steps = 16
	}
	if steps > 128 {
		steps = 128
	}

	// Press whatever is held. The release is deferred so every error path below lets go:
	// a drag that fails with a button still down leaves the application in a state the
	// caller never asked for.
	var release func() error
	if hold.Button != "" {
		down, up, err := buttonFlags(hold.Button)
		if err != nil {
			return err
		}
		var dn winInput
		dn.setMouse(winMouseInput{Flags: down})
		if err := sendInputs([]winInput{dn}); err != nil {
			return err
		}
		release = func() error {
			var u winInput
			u.setMouse(winMouseInput{Flags: up})
			return sendInputs([]winInput{u})
		}
	} else {
		c, err := keyspec.Parse(hold.Keys)
		if err != nil {
			return err
		}
		mods, main := chordParts(c)
		downs := make([]winInput, 0, len(mods)+1)
		for _, m := range mods {
			downs = append(downs, keyEvent(m, false))
		}
		downs = append(downs, keyEvent(main, false))
		if err := sendInputs(downs); err != nil {
			return err
		}
		release = func() error {
			ups := make([]winInput, 0, len(mods)+1)
			// Released in reverse: a modifier let go before the key it modifies turns the
			// remaining keypress into something else entirely.
			ups = append(ups, keyEvent(main, true))
			for i := len(mods) - 1; i >= 0; i-- {
				ups = append(ups, keyEvent(mods[i], true))
			}
			return sendInputs(ups)
		}
	}

	stepDelay := DragStepDelay
	if steps > 32 {
		stepDelay = (2 * time.Second) / time.Duration(steps)
	}
	sentX, sentY := 0, 0
	for i := 1; i <= steps; i++ {
		tx := dx * i / steps
		ty := dy * i / steps
		var in winInput
		in.setMouse(winMouseInput{Dx: int32(tx - sentX), Dy: int32(ty - sentY), Flags: mouseMove})
		if err := sendInputs([]winInput{in}); err != nil {
			_ = release()
			return err
		}
		sentX, sentY = tx, ty
		if err := sleepCtx(ctx, stepDelay); err != nil {
			_ = release()
			return err
		}
	}
	return release()
}

// DragStepDelay is the gap between the movement steps of a drag.
const DragStepDelay = 15 * time.Millisecond

// ScrollAt moves to a point and turns the wheel.
//
// A positive delta scrolls up, away from the user, which is the direction the
// tool's description promises. One notch is 120 units, so the caller passes
// notches and they are multiplied here.
func (d *desktop) ScrollAt(_ context.Context, x, y, delta int) error {
	if delta == 0 {
		return fmt.Errorf("delta=0 would do nothing; pass a positive number to scroll up or a negative one to scroll down")
	}
	if delta > 100 || delta < -100 {
		return fmt.Errorf("delta=%d is out of range; it is counted in wheel notches, so ±1..±20 is the useful range", delta)
	}
	events := []winInput{moveEvent(x, y)}
	var wheel winInput
	wheel.setMouse(winMouseInput{
		MouseData: uint32(int32(delta * wheelDelta)),
		Flags:     mouseWheel,
	})
	events = append(events, wheel)
	return sendInputs(events)
}

// TypeText sends text as Unicode key events.
//
// KEYEVENTF_UNICODE bypasses the keyboard layout entirely: it delivers the
// characters themselves, so Chinese, emoji and accented letters arrive intact on
// any layout and no shift state is involved. Newlines become VK_RETURN because a
// literal CR is not something any application types.
func (d *desktop) TypeText(_ context.Context, text string) error {
	if text == "" {
		return fmt.Errorf("text is empty; nothing to type")
	}
	events := make([]winInput, 0, len(text)*2)
	enterScan := uint16(mapVirtualKey(0x0D))
	for _, u := range utf16Units(text) {
		if u == '\r' {
			continue // handled together with the following '\n'
		}
		if u == '\n' {
			var down, up winInput
			down.setKey(winKeybdInput{Vk: 0x0D, Scan: enterScan})
			up.setKey(winKeybdInput{Vk: 0x0D, Scan: enterScan, Flags: keyUp})
			events = append(events, down, up)
			continue
		}
		var down, up winInput
		down.setKey(winKeybdInput{Scan: u, Flags: keyUnicode})
		up.setKey(winKeybdInput{Scan: u, Flags: keyUnicode | keyUp})
		events = append(events, down, up)
	}
	// SendInput takes the whole array at once; chunking keeps the peak allocation
	// bounded for a long string. The tool layer calls this once per chunk so the
	// stop can be checked in between.
	const chunk = 512
	for start := 0; start < len(events); start += chunk {
		end := start + chunk
		if end > len(events) {
			end = len(events)
		}
		if err := sendInputs(events[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// utf16Units converts a string to UTF-16 code units, which is what
// KEYEVENTF_UNICODE carries. Characters outside the BMP (emoji, rare CJK) become
// a surrogate pair, and sending them as two units is how Windows expects them.
func utf16Units(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for _, r := range s {
		if r < 0x10000 {
			out = append(out, uint16(r))
			continue
		}
		r -= 0x10000
		out = append(out, uint16(0xD800+(r>>10)), uint16(0xDC00+(r&0x3FF)))
	}
	return out
}

// chordKeys splits a chord into its modifier keys, in the order they should go down,
// and the key itself.
type chordKey struct {
	vk  uint32
	ext bool
}

func chordParts(c keyspec.Chord) (mods []chordKey, main chordKey) {
	for _, m := range []struct {
		bit uint32
		vk  uint32
		ext bool
	}{
		{keyspec.ModCtrl, 0x11, false},
		{keyspec.ModAlt, 0x12, false},
		{keyspec.ModShift, 0x10, false},
		{keyspec.ModWin, 0x5B, true},
	} {
		if c.Mods&m.bit != 0 {
			mods = append(mods, chordKey{m.vk, m.ext})
		}
	}
	return mods, chordKey{c.VK, c.Extended}
}

// keyEvent builds one KEYBDINPUT for a virtual key.
func keyEvent(k chordKey, up bool) winInput {
	var in winInput
	var flags uint32
	if k.ext {
		flags |= keyExtended
	}
	if up {
		flags |= keyUp
	}
	in.setKey(winKeybdInput{Vk: uint16(k.vk), Scan: uint16(mapVirtualKey(k.vk)), Flags: flags})
	return in
}

// PressKey sends one chord: modifiers down, key down, key up, modifiers up.
//
// The modifiers are released in reverse order, which is what a person does and what
// applications that track modifier state expect.
func (d *desktop) PressKey(_ context.Context, chord string) error {
	c, err := keyspec.Parse(chord)
	if err != nil {
		return err
	}
	mods, main := chordParts(c)
	events := make([]winInput, 0, len(mods)*2+2)
	for _, m := range mods {
		events = append(events, keyEvent(m, false))
	}
	events = append(events, keyEvent(main, false), keyEvent(main, true))
	for i := len(mods) - 1; i >= 0; i-- {
		events = append(events, keyEvent(mods[i], true))
	}
	return sendInputs(events)
}

// KeyDown presses the modifiers and the key without releasing either.
//
// The whole thing goes in ONE SendInput call so an application cannot observe a moment
// where the modifier is down and the key is not — which is a different, meaningless
// state that some programs act on.
func (d *desktop) KeyDown(_ context.Context, chord string) error {
	c, err := keyspec.Parse(chord)
	if err != nil {
		return err
	}
	mods, main := chordParts(c)
	events := make([]winInput, 0, len(mods)+1)
	for _, m := range mods {
		events = append(events, keyEvent(m, false))
	}
	events = append(events, keyEvent(main, false))
	return sendInputs(events)
}

// KeyUp releases the key and then the modifiers, in that order.
func (d *desktop) KeyUp(_ context.Context, chord string) error {
	c, err := keyspec.Parse(chord)
	if err != nil {
		return err
	}
	mods, main := chordParts(c)
	events := make([]winInput, 0, len(mods)+1)
	events = append(events, keyEvent(main, true))
	for i := len(mods) - 1; i >= 0; i-- {
		events = append(events, keyEvent(mods[i], true))
	}
	return sendInputs(events)
}

// Foreground names the window that would receive input now.
func (d *desktop) Foreground(context.Context) (string, error) {
	return describeForeground(), nil
}
