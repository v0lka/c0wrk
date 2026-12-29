package embedding

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

func TestFixCoreMLInputs(t *testing.T) {
	field := func(key protowire.Number, data []byte) []byte {
		return protowire.AppendBytes(protowire.AppendTag(nil, key, protowire.BytesType), data)
	}
	model := func(first, second []byte) []byte {
		shape := append(field(1, first), field(1, second)...)
		graph := field(5, bytes.Repeat([]byte("batch_size"), 14))
		for _, name := range []string{"input_ids", "attention_mask", "token_type_ids"} {
			input := append(field(1, []byte(name)), field(2, field(1, field(2, shape)))...)
			graph = append(graph, field(11, input)...)
		}
		return append(field(7, graph), field(2, []byte("producer"))...)
	}
	batch := field(2, []byte("batch_size"))
	seq := field(2, []byte("sequence_length"))
	got, err := fixCoreMLInputs(model(batch, seq), 8, 512)
	want := model([]byte{8, 8}, []byte{8, 128, 4})
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("fixCoreMLInputs(8,512) = %x, %v; want %x, nil", got, err, want)
	}
	for name, data := range map[string][]byte{
		"truncated": {0x3a, 2, 1}, "empty": nil, "missing inputs": field(7, nil),
		"swapped axes": model(seq, batch), "partial": model(batch, nil),
	} {
		if _, err := fixCoreMLInputs(data, 8, 512); err == nil {
			t.Errorf("fixCoreMLInputs(%s) error = nil, want malformed model error", name)
		}
	}
}
