//go:build darwin

package main

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Foundation

#import <Foundation/Foundation.h>

static void disableAutomaticTextSubstitutions() {
	NSUserDefaults *defaults = [NSUserDefaults standardUserDefaults];
	[defaults setBool:NO forKey:@"NSAutomaticDashSubstitutionEnabled"];
	[defaults setBool:NO forKey:@"NSAutomaticTextReplacementEnabled"];
	[defaults setBool:NO forKey:@"NSAutomaticSpellingCorrectionEnabled"];
}
*/
import "C"

// disableTextSubstitutions turns off macOS typing substitutions for this app.
// Paste goes through execCommand('insertText') (menu.go), which WebKit treats
// as typing, so smart dashes turned a pasted "KEY-----" into "KEY——". Every
// field here holds keys, flags or YAML, where any rewrite corrupts the value.
// Wails already disables smart quotes the same way. The values go in the app's
// own domain because the system-wide setting outranks registered defaults.
func disableTextSubstitutions() {
	C.disableAutomaticTextSubstitutions()
}
