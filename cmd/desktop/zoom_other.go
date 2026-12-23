//go:build !darwin

package main

// Wails has no zoom call for a running web view, so the page scales itself,
// which it can only be told once it has loaded.
const zoomBeforeFirstPage = false

func (a *DesktopApp) setWebViewZoom(percent int) {
	a.execJS(zoomScript(percent))
}
