//go:build !darwin

package main

// Wails has no zoom call for a running web view.
const pageScalesItself = true

func (a *DesktopApp) setWebViewZoom(percent int) {
	a.execJS(zoomScript(percent))
}
