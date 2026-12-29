package embedding

import (
	"errors"
	"fmt"
	"io"
	"os"

	"google.golang.org/protobuf/encoding/protowire"
)

// onnxruntime_go lacks AddFreeDimensionOverrideByName. Specialize a private
// model buffer before ORT partitions the graph, never the installed model.
func coreMLModel(path string, rows, seqLen int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const maxModelBytes = 512 << 20
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxModelBytes {
		return nil, fmt.Errorf("expected a regular ONNX file of 1..%d bytes, got %s (%d bytes)", maxModelBytes, info.Mode(), info.Size())
	}
	model := make([]byte, info.Size())
	if _, err := io.ReadFull(f, model); err != nil {
		return nil, err
	}
	return fixCoreMLInputs(model, rows, seqLen)
}

func fixCoreMLInputs(model []byte, rows, seqLen int) ([]byte, error) {
	// ONNX ModelProto.graph → GraphProto.input → ValueInfoProto.type →
	// TypeProto.tensor_type → Tensor.shape → TensorShapeProto.dim.
	path := []protowire.Number{7, 11, 2, 1, 2, 1}
	axes := [...]string{"batch_size", "sequence_length"}
	sizes := [...]int{rows, seqLen}
	var rewrite func([]byte, int) ([]byte, error)
	rewrite = func(msg []byte, depth int) ([]byte, error) {
		// Only shrinking substitutions: compact in place without copying weights
		// into another model-sized allocation at every level.
		out := msg[:0]
		count := 0
		for len(msg) > 0 {
			num, typ, n := protowire.ConsumeField(msg)
			if n < 0 {
				return nil, protowire.ParseError(n)
			}
			field := msg[:n]
			msg = msg[n:]
			if num != path[depth] {
				out = append(out, field...)
				continue
			}
			if typ != protowire.BytesType {
				return nil, fmt.Errorf("invalid ONNX input field at depth %d", depth)
			}
			_, _, tag := protowire.ConsumeTag(field)
			child, _ := protowire.ConsumeBytes(field[tag:])
			if depth == len(path)-1 {
				// Dimension.oneof: replace dim_param (2) with dim_value (1).
				key, kind, k := protowire.ConsumeTag(child)
				if count >= len(axes) || k < 0 || key != 2 || kind != protowire.BytesType {
					return nil, errors.New("expected two symbolic ONNX input dimensions")
				}
				name, size := protowire.ConsumeString(child[k:])
				if size != len(child)-k || name != axes[count] || sizes[count] <= 0 {
					return nil, fmt.Errorf("expected ONNX input axis %d to be %s", count, axes[count])
				}
				child = protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), uint64(sizes[count]))
			} else {
				var err error
				child, err = rewrite(child, depth+1)
				if err != nil {
					return nil, err
				}
			}
			out = protowire.AppendTag(out, num, typ)
			out = protowire.AppendBytes(out, child)
			count++
		}
		want := [...]int{1, 3, 1, 1, 1, 2}
		if count != want[depth] {
			return nil, fmt.Errorf("ONNX input path depth %d: got %d fields, want %d", depth, count, want[depth])
		}
		return out, nil
	}
	return rewrite(model, 0)
}
