package main

import "github.com/wailsapp/wails/v2/pkg/options"

const (
	defaultWindowWidth   = 1920
	defaultWindowHeight  = 1150
	fallbackWindowWidth  = 1440
	fallbackWindowHeight = 900
	minWindowWidth       = 800
	minWindowHeight      = 600
	// Full-screen bounds on macOS include the menu bar (~37pt with notch),
	// bottom Dock (~60–80pt at typical sizes), and standard title bar (~28pt,
	// since Wails sizes the content rect). Reserve at least 150pt vertically so
	// centered windows on 13"–16" MacBooks clear standard OS chrome.
	fullScreenVerticalChromeReserve = 150
	// Wails on Windows scales Width/Height by DPI, reads them back via integer
	// division in SetMinSize, and issues an unscaled MoveWindow if the rounded
	// readback falls below MinWidth/MinHeight. Leave 2 logical px of slack
	// whenever min bounds are reduced below the standard floor.
	minBoundRoundingSlack = 2
)

// initialWindowBounds returns (width, height, minWidth, minHeight, startState)
// in logical pixels for Wails startup.
//
// When screen dimensions are unavailable (e.g. Linux before GTK init, or a
// failed OS query), it falls back to 1440x900 Maximised so smaller screens
// never overflow. When screen dimensions are available (macOS, Windows), it
// starts in Normal state targeting 1920x1150 clamped to fit inside the display
// with OS chrome headroom.
func initialWindowBounds(screenW, screenH int, isWorkArea bool) (width, height, minW, minH int, startState options.WindowStartState) {
	if screenW <= 0 || screenH <= 0 {
		return fallbackWindowWidth, fallbackWindowHeight, minWindowWidth, minWindowHeight, options.Maximised
	}

	var maxW, maxH int
	if isWorkArea {
		// OS work area (Windows rcWork) already excludes the taskbar; leave a
		// small margin around the frameless window.
		maxW = screenW * 96 / 100
		maxH = screenH * 94 / 100
	} else {
		// Full display bounds (macOS CGDisplayBounds) include menu bar, Dock,
		// and the native title bar outside the content rect.
		maxW = screenW * 94 / 100
		maxH = min(screenH*90/100, screenH-fullScreenVerticalChromeReserve)
	}
	if maxW <= 0 {
		maxW = screenW
	}
	if maxH <= 0 {
		maxH = screenH
	}

	width = min(defaultWindowWidth, maxW)
	height = min(defaultWindowHeight, maxH)
	minW = min(minWindowWidth, max(1, width-minBoundRoundingSlack))
	minH = min(minWindowHeight, max(1, height-minBoundRoundingSlack))
	return width, height, minW, minH, options.Normal
}
