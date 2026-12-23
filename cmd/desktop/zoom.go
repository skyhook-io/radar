package main

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"strconv"
	"strings"
)

// The zoom is a whole percentage in its own file, which exists only while the
// zoom isn't 100%. The page's storage can't hold it: that belongs to an address
// with a port in it, and the macOS web view needs the zoom before it has a page.
const (
	desktopZoomFile = "desktop-zoom"

	defaultZoom = 100
	minZoom     = 50
	maxZoom     = 200
	zoomStep    = 10
)

func clampZoom(percent int) int { return max(minZoom, min(maxZoom, percent)) }

func savedZoom(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return defaultZoom
	}
	percent, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return defaultZoom
	}
	return clampZoom(percent)
}

func saveZoom(path string, percent int) error {
	if percent != defaultZoom {
		return writeDesktopState(path, strconv.Itoa(percent))
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (a *DesktopApp) loadZoom(path string) {
	a.zoomPath, a.zoom = path, savedZoom(path)
}

func (a *DesktopApp) currentZoom() int {
	a.zoomMu.Lock()
	defer a.zoomMu.Unlock()
	return a.zoom
}

func (a *DesktopApp) zoomBy(delta int) {
	a.zoomMu.Lock()
	defer a.zoomMu.Unlock()
	if next := clampZoom(a.zoom + delta); next != a.zoom {
		a.setZoomLocked(next)
	}
}

// resetZoom saves even at 100%, which also clears a file Radar couldn't read.
func (a *DesktopApp) resetZoom() {
	a.zoomMu.Lock()
	defer a.zoomMu.Unlock()
	a.setZoomLocked(defaultZoom)
}

func (a *DesktopApp) setZoomLocked(percent int) {
	a.zoom = percent
	a.applyZoom(percent)
	if err := saveZoom(a.zoomPath, percent); err != nil {
		log.Printf("[desktop] Failed to save zoom: %v", err)
	}
}

// Where the page scales itself (web/src/utils/desktop-zoom.ts), it gets the
// zoom from its address when it loads and from an event when it changes.

func zoomFactor(percent int) string {
	return strconv.FormatFloat(float64(percent)/100, 'f', -1, 64)
}

func zoomFragment(percent int) string { return "#desktop-zoom=" + zoomFactor(percent) }

func zoomScript(percent int) string {
	return "window.dispatchEvent(new CustomEvent('radar:desktop-zoom',{detail:" + zoomFactor(percent) + "}))"
}
