//go:build !darwin && !windows

package main

// primaryScreenBounds returns zero on platforms without a pre-init screen
// query (Linux/GTK), causing initialWindowBounds to keep Maximised startup so
// smaller or HiDPI Linux displays never overflow.
func primaryScreenBounds() (width, height int, isWorkArea bool) {
	return 0, 0, false
}
