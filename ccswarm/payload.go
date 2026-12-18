package ccswarm

import (
	"encoding/binary"
	"encoding/json"
	"time"
	"unicode/utf8"
)

// AgentMessage.step_payload is a base64-encoded Cortex step. Keep it
// intact, including settings and media. Only the two text alternatives
// have a counterpart in the recipient's transcript.
func (d *Delivery) describeStep() {
	var step []byte
	if json.Unmarshal(d.StepPayload, &step) != nil {
		return
	}
	var kind string
	var text []byte
	switch stepNumber(step, 1) {
	case 14: // CortexStepUserInput.user_response
		kind = "USER_INPUT"
		text = stepBytes(stepBytes(step, 19), 2)
	case 101: // CortexStepSystemMessage.message
		kind = "SYSTEM_MESSAGE"
		text = stepBytes(stepBytes(step, 114), 1)
	default:
		return
	}
	if len(text) == 0 || !utf8.Valid(text) {
		return
	}
	d.PayloadType, d.PayloadText = kind, string(text)
	// The step's creation time can precede the inbox timestamp.
	ts := stepBytes(stepBytes(step, 5), 1)
	sec, ns := stepNumber(ts, 1), stepNumber(ts, 2)
	if sec > 0 && sec <= 253402300799 && ns < 1e9 {
		d.PayloadTime = time.Unix(int64(sec), int64(ns)).UTC()
	}
}

func stepBytes(msg []byte, field uint64) []byte {
	v, _ := stepField(msg, field<<3|2)
	return v
}

func stepNumber(msg []byte, field uint64) uint64 {
	_, n := stepField(msg, field<<3)
	return n
}

// stepField reads one singular protobuf field. Unsupported or malformed
// input, including duplicate tags, leaves the payload opaque.
func stepField(msg []byte, want uint64) ([]byte, uint64) {
	var data []byte
	var number uint64
	found := false
	for len(msg) > 0 {
		tag, n := binary.Uvarint(msg)
		if n <= 0 || tag>>3 == 0 || tag>>3 >= 1<<29 {
			return nil, 0
		}
		msg = msg[n:]
		var size, value uint64
		switch tag & 7 {
		case 0:
			value, n = binary.Uvarint(msg)
			if n <= 0 {
				return nil, 0
			}
			size = uint64(n)
		case 1:
			size = 8
		case 2:
			size, n = binary.Uvarint(msg)
			if n <= 0 {
				return nil, 0
			}
			msg = msg[n:]
		case 5:
			size = 4
		default:
			return nil, 0
		}
		if size > uint64(len(msg)) {
			return nil, 0
		}
		if tag == want {
			if found {
				return nil, 0
			}
			data, number, found = msg[:size], value, true
		}
		msg = msg[size:]
	}
	return data, number
}
