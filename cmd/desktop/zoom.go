package main

import (
	"errors"
	"io/fs"
	"log"
	"os"
	goruntime "runtime"
	"strconv"
	"strings"
)

// The zoom is a whole percentage in its own file, which exists only while the
// zoom isn't 100%. The page's storage can't hold it: that belongs to an address
// with a port in it, and a web view that zooms itself needs it before any page.
const (
	desktopZoomFile = "desktop-zoom"

	defaultZoom = 100
	minZoom     = 50
	maxZoom     = 200
	zoomStep    = 10
)

// The web view's own zoom is better where Desktop can reach it: in a page
// scaled with CSS, menus placed at measured positions land away from their
// button.
const pageScalesItself = goruntime.GOOS == "windows"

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
	a.startZoom = a.zoom
}

// pageZoom is what the page has to scale by where the web view keeps the zoom
// it started with.
func (a *DesktopApp) pageZoom(percent int) float64 {
	return float64(percent) / float64(a.startZoom)
}

func (a *DesktopApp) currentZoom() int {
	a.zoomMu.Lock()
	defer a.zoomMu.Unlock()
	return a.zoom
}

func (a *DesktopApp) zoomBy(delta int) {
	a.zoomMu.Lock()
	defer a.zoomMu.Unlock()
	a.setZoomLocked(clampZoom(a.zoom + delta))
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

func zoomFragment(factor float64) string {
	return "#desktop-zoom=" + strconv.FormatFloat(factor, 'f', -1, 64)
}

func zoomScript(factor float64) string {
	return "window.dispatchEvent(new CustomEvent('radar:desktop-zoom',{detail:" + strconv.FormatFloat(factor, 'f', -1, 64) + "}))"
}
