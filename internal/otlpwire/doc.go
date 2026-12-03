// Package otlpwire encodes and decodes OTLP/JSON trace requests and responses.
// Use encoding/json to write a Request. DecodeRequest and DecodeResponse read
// one bounded document each. The package implements no transport.
package otlpwire

//go:generate sh testdata/generate.sh
