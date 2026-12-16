package piread_test

import (
	"fmt"

	"github.com/tmc/cc/internal/piread"
)

func ExampleDecoder() {
	var d piread.Decoder
	for _, line := range []string{
		`{"type":"session","version":3,"id":"sample"}`,
		`{"type":"message","id":"a","message":{"role":"user","content":"hello"}}`,
	} {
		e, ok, err := d.Decode([]byte(line))
		if err != nil {
			fmt.Println(err)
			return
		}
		if ok {
			fmt.Println(e.SessionID, e.Type)
		}
	}
	// Output:
	// sample session_meta
	// sample user
}

func ExampleDecoder_Started() {
	var d piread.Decoder
	fmt.Println(d.Started())
	d.Decode([]byte(`{"type":"session","id":"demo"}`))
	fmt.Println(d.Started())
	// Output:
	// false
	// true
}

func ExampleDecoder_Decode() {
	var d piread.Decoder
	d.Decode([]byte(`{"type":"session","version":3,"id":"live"}`))
	e, ok, err := d.Decode([]byte(`{"type":"message_end","message":{"role":"assistant","model":"alias","responseModel":"resolved","content":"done"}}`))
	if err == nil && ok {
		fmt.Println(e.RequestedModel, e.Message.Model, e.Message.TextContent())
	}
	// Output:
	// alias resolved done
}
