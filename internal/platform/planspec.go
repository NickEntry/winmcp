package platform

// Building the coordinate plan for a delivered picture.
//
// This lives on its own, with no build tag, because getting it wrong is silent and
// expensive: the screenshot looks right, the coordinates look plausible, and every click
// is a few dozen pixels off. It has now been wrong twice, both times because the plan was
// built from the framed canvas instead of the picture inside it.

import "winmcp/internal/coord"

// PlanForShot builds the plan for a picture that may or may not be framed.
//
// pictureW/H is the size of the monitor's own image — the thing that was actually
// shrunk — and must never be the framed canvas's size. padX/padY is where that image
// sits inside what the caller receives.
func PlanForShot(index int, deviceName string, bounds coord.Rect, nativeW, nativeH, pictureW, pictureH, padX, padY int) (coord.Plan, error) {
	p, err := coord.PlanFromSizes(index, deviceName, bounds, nativeW, nativeH, pictureW, pictureH)
	if err != nil {
		return coord.Plan{}, err
	}
	if padX != 0 || padY != 0 {
		p = p.WithPad(padX, padY)
	}
	return p, nil
}
