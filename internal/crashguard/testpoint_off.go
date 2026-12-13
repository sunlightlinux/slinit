//go:build !paniconce

package crashguard

// TestPoint is nothing in a production build; see testpoint_on.go.
func TestPoint(string) {}
