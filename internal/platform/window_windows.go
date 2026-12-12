//go:build windows

package platform

// Capturing one window instead of a display.
//
// The reason this exists: with a display capture, a model that wants to look at one
// window gets the whole desktop and has to work out which part is which. Another window
// dragged over the target changes the picture without changing anything the model cares
// about, and a coordinate it read off a previous screenshot lands somewhere else.
//
// A window capture has none of those problems, and it works on a window that is partly
// off screen or behind another one — PrintWindow asks the window to draw itself rather
// than reading the display surface.
//
// It does work on a game running in windowed or borderless mode: measured on Genshin
// Impact, a window capture returned the full frame. The limit is narrower than "games do
// not work": an application in EXCLUSIVE fullscreen renders to a swapchain PrintWindow
// does not see, and that is what comes back blank. The distinction matters because
// borderless is the common setting, so the pessimistic version of this note would have
// discouraged a call that works.

import (
	"context"
	"fmt"
	"image"
	"time"

	"github.com/go-mswin/screencapture"

	"winmcp/internal/coord"
)

// Windows lists the top-level windows that can be captured on their own.
//
// Minimised and cloaked windows are included but flagged: a caller asking for them gets
// an empty picture, and being told why is better than receiving a blank rectangle.
func (d *desktop) Windows(ctx context.Context) ([]Window, error) {
	content, err := screencapture.Shareable(ctx)
	if err != nil {
		return nil, describeCaptureErr("listing windows", err)
	}
	wins := content.Windows
	out := make([]Window, 0, len(wins))
	for _, w := range wins {
		out = append(out, Window{
			ID:        w.ID,
			Title:     w.Title,
			ClassName: w.ClassName,
			AppName:   w.AppName,
			PID:       w.PID,
			X:         w.Bounds.X,
			Y:         w.Bounds.Y,
			W:         w.Bounds.W,
			H:         w.Bounds.H,
			Active:    w.Active,
			Minimized: w.Minimized,
			Cloaked:   w.Cloaked,
		})
	}
	return out, nil
}

// CaptureWindow grabs one window.
//
// The returned Shot's Plan maps the picture back to the window's rectangle on the
// virtual screen, so a coordinate read off the image can be turned into a screen pixel
// and clicked — which is the whole point of being able to capture a window at all.
func (d *desktop) CaptureWindow(ctx context.Context, req WindowCaptureRequest) (*Shot, error) {
	content, err := screencapture.Shareable(ctx)
	if err != nil {
		return nil, describeCaptureErr("listing windows", err)
	}
	win, err := content.Window(req.ID)
	if err != nil {
		// The handle is only valid while the window lives. A caller that stored one and
		// came back later gets this, and the remedy is to list again rather than retry.
		return nil, fmt.Errorf("window %#x is gone (handles are only valid while the window lives; list windows again): %w", req.ID, err)
	}
	if win.Minimized {
		return nil, fmt.Errorf("window %#x (%q) is minimised, so it has no pixels to capture; restore it first", req.ID, win.Title)
	}

	opt := screencapture.Options{
		FPS: 4,
		// A window capture always goes through GDI: PrintWindow is the GDI path, and
		// Desktop Duplication captures displays, not windows.
		Backend: screencapture.BackendGDI,
	}
	stream, err := screencapture.CaptureWindow(ctx, win, opt)
	if err != nil {
		return nil, describeCaptureErr("capturing the window", err)
	}
	defer stream.Close()

	frame, err := grabFrame(ctx, stream)
	if err != nil {
		return nil, err
	}
	img, err := frame.NRGBAOpaque()
	if err != nil {
		return nil, fmt.Errorf("converting the captured frame to an image: %w", err)
	}

	var out image.Image = img
	if req.MaxEdge > 0 {
		out = downscale(img, req.MaxEdge)
	}

	b := win.Bounds
	// The plan is built from the picture's own size, never from anything the frame
	// happens to be padded to. Same rule as the display path, for the same reason.
	plan, err := coord.PlanFromSizes(-1, win.ClassName,
		coord.Rect{X: b.X, Y: b.Y, W: b.W, H: b.H},
		b.W, b.H, out.Bounds().Dx(), out.Bounds().Dy())
	if err != nil {
		return nil, err
	}

	return &Shot{
		Image:        out,
		Width:        out.Bounds().Dx(),
		Height:       out.Bounds().Dy(),
		MonitorIndex: -1,
		MonitorName:  fmt.Sprintf("%s — %q", win.AppName, win.Title),
		Bounds:       [4]int{b.X, b.Y, b.W, b.H},
		NativeWidth:  b.W,
		NativeHeight: b.H,
		Backend:      BackendGDI,
		Note: fmt.Sprintf("window capture of %q (%s). PrintWindow asks the window to draw itself, "+
			"so this works even when the window is partly covered or partly off screen. "+
			"A game in windowed or borderless mode captures normally; only exclusive fullscreen "+
			"renders to a swapchain PrintWindow cannot see, and that comes back blank with a warning.",
			win.Title, win.AppName),
		Uniform:    isUniform(out),
		CapturedAt: time.Now().Format(time.RFC3339),
		Plan:       plan,
	}, nil
}
