package sjtu

import "testing"

func TestNilObjectString(t *testing.T) {
	var o *Object
	if got := o.String(); got != "<nil>" {
		t.Fatal(got)
	}
}
