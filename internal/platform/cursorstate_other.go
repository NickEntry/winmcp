//go:build !windows

package platform

// monitorCentres has no meaning off Windows: there is no desktop backend, so there is
// no pointer to have been captured by anything.
func monitorCentres() ([]cursorCentre, error) { return nil, nil }
