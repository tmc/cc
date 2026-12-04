package mcpstdio_test

import (
	"context"
	"os"
	"strings"

	"github.com/tmc/cc/internal/mcpstdio"
)

func ExampleServer_Serve() {
	s := mcpstdio.Server{Name: "example", Version: "1"}
	request := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	s.Serve(context.Background(), request, os.Stdout)
	// Output: {"jsonrpc":"2.0","id":1,"result":{}}
}
