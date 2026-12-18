package journal

import "testing"

// BenchmarkSetTime measures the clock work of stamping one event.
func BenchmarkSetTime(b *testing.B) {
	var e Event
	for i := 0; i < b.N; i++ {
		e.Now()
	}
}
