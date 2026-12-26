package service

import (
	"reflect"
	"testing"
)

// PID 1 keeps a record for every service loaded, and a flag alone between two
// wider fields costs eight bytes in each. Put a new one beside others.
func TestRecordPadding(t *testing.T) {
	ty := reflect.TypeOf(ServiceRecord{})
	var end, padding uintptr
	for i := range ty.NumField() {
		f := ty.Field(i)
		if gap := f.Offset - end; gap > 0 {
			padding += gap
			t.Logf("%d bytes before %s", gap, f.Name)
		}
		end = f.Offset + f.Type.Size()
	}
	if padding > 300 {
		t.Errorf("%d of the record's %d bytes are padding", padding, ty.Size())
	}
}
