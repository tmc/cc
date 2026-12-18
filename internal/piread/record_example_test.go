package piread_test

import (
	"fmt"

	"github.com/tmc/cc/internal/piread"
)

func ExampleDecodeRecord() {
	e, err := piread.DecodeRecord([]byte(`{"type":"model_change"}`))
	fmt.Println(e.Subtype, err)
	// Output: model_switch <nil>
}
