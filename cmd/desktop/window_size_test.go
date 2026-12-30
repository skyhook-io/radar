package main

import (
	"testing"

	"github.com/wailsapp/wails/v2/pkg/options"
)

func TestInitialWindowBounds(t *testing.T) {
	tests := []struct {
		name                             string
		screenW, screenH                 int
		isWorkArea                       bool
		wantW, wantH, wantMinW, wantMinH int
		wantState                        options.WindowStartState
	}{
		{"unknown screen (Linux fallback) stays Maximised", 0, 0, false, 1440, 900, 800, 600, options.Maximised},
		{"macOS 6K scaled display keeps 1920x1150 Normal", 3008, 1692, false, 1920, 1150, 800, 600, options.Normal},
		{"macOS 1440p monitor keeps 1920x1150 Normal", 2560, 1440, false, 1920, 1150, 800, 600, options.Normal},
		{"macOS 16in MacBook Pro clears menu bar, title bar, and Dock", 1728, 1117, false, 1624, 967, 800, 600, options.Normal},
		{"macOS 14in MacBook Pro clears menu bar, title bar, and Dock", 1512, 982, false, 1421, 832, 800, 600, options.Normal},
		{"macOS 1080p external clears menu bar, title bar, and Dock", 1920, 1080, false, 1804, 930, 800, 600, options.Normal},
		{"Windows 1440p work area keeps 1920x1150 Normal", 2560, 1400, true, 1920, 1150, 800, 600, options.Normal},
		{"Windows 1080p work area clamps cleanly", 1920, 1040, true, 1843, 977, 800, 600, options.Normal},
		{"Windows 1080p at 175% DPI leaves rounding slack below logical height", 1097, 569, true, 1053, 534, 800, 532, options.Normal},
		{"Windows 1080p at 200% DPI leaves rounding slack below logical height", 960, 520, true, 921, 488, 800, 486, options.Normal},
		{"tiny screen clamps both size and min bounds with slack", 640, 480, false, 601, 330, 599, 328, options.Normal},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotW, gotH, gotMinW, gotMinH, gotState := initialWindowBounds(tc.screenW, tc.screenH, tc.isWorkArea)
			if gotW != tc.wantW || gotH != tc.wantH || gotMinW != tc.wantMinW || gotMinH != tc.wantMinH || gotState != tc.wantState {
				t.Errorf("initialWindowBounds(%d, %d, %v) = (%d, %d, min %d, %d, state %v), want (%d, %d, min %d, %d, state %v)",
					tc.screenW, tc.screenH, tc.isWorkArea,
					gotW, gotH, gotMinW, gotMinH, gotState,
					tc.wantW, tc.wantH, tc.wantMinW, tc.wantMinH, tc.wantState)
			}
			if gotState == options.Normal {
				if gotMinW > gotW || gotMinH > gotH {
					t.Errorf("min bounds (%dx%d) exceed window size (%dx%d)", gotMinW, gotMinH, gotW, gotH)
				}
				// Verify Wails Windows fractional-DPI SetSize -> Size() readback
				// never drops below min bounds (which would trigger an unscaled MoveWindow).
				for _, dpi := range []int{120, 144, 168, 192} { // 125%, 150%, 175%, 200%
					scaledW := gotW * dpi / 96
					scaledH := gotH * dpi / 96
					readbackW := scaledW * 96 / dpi
					readbackH := scaledH * 96 / dpi
					if readbackW < gotMinW || readbackH < gotMinH {
						t.Errorf("at DPI %d: readback %dx%d < min %dx%d", dpi, readbackW, readbackH, gotMinW, gotMinH)
					}
				}
			}
		})
	}
}
