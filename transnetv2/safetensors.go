package transnetv2

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
)

// tensorEntry is a tensor of a safetensors file as its header describes it.
type tensorEntry struct {
	Dtype   string `json:"dtype"`
	Shape   []int  `json:"shape"`
	Offsets [2]int `json:"data_offsets"`
}

// safetensors is a safetensors file read from memory: 8 bytes of little-endian header length, a
// JSON header naming each tensor's dtype, shape and byte offsets (from the end of the header),
// then the raw little-endian data. Only the tensors asked for (float32) are read: the others (the
// second head cls_layer2, the int64 num_batches_tracked of the batch norms) are never looked at.
type safetensors struct {
	entries map[string]tensorEntry
	body    []byte
}

func parseSafetensors(raw []byte) (*safetensors, error) {
	if len(raw) < 8 {
		return nil, errors.New("weights: too short for a safetensors file")
	}
	n := binary.LittleEndian.Uint64(raw[:8])
	if n > uint64(len(raw)-8) {
		return nil, fmt.Errorf("weights: header length %d beyond the %d bytes of the file", n, len(raw))
	}
	var header map[string]json.RawMessage
	if err := json.Unmarshal(raw[8:8+n], &header); err != nil {
		return nil, fmt.Errorf("weights: header: %w", err)
	}
	st := &safetensors{entries: make(map[string]tensorEntry, len(header)), body: raw[8+n:]}
	for name, msg := range header {
		if name == "__metadata__" {
			continue
		}
		var entry tensorEntry
		if err := json.Unmarshal(msg, &entry); err != nil {
			return nil, fmt.Errorf("weights: tensor %s: %w", name, err)
		}
		st.entries[name] = entry
	}
	return st, nil
}

// float32s returns the float32 tensor name, which must have exactly the given shape.
func (st *safetensors) float32s(name string, shape ...int) ([]float32, error) {
	entry, ok := st.entries[name]
	if !ok {
		return nil, fmt.Errorf("weights: tensor %s missing", name)
	}
	if entry.Dtype != "F32" {
		return nil, fmt.Errorf("weights: tensor %s is %s, not F32", name, entry.Dtype)
	}
	if !slices.Equal(entry.Shape, shape) {
		return nil, fmt.Errorf("weights: tensor %s has the shape %v, not %v", name, entry.Shape, shape)
	}
	count := 1
	for _, d := range shape {
		count *= d
	}
	begin, end := entry.Offsets[0], entry.Offsets[1]
	if begin < 0 || end > len(st.body) || end-begin != count*4 {
		return nil, fmt.Errorf("weights: tensor %s: offsets %v do not hold %d float32 values", name, entry.Offsets, count)
	}
	data := make([]float32, count)
	for i := range data {
		data[i] = math.Float32frombits(binary.LittleEndian.Uint32(st.body[begin+4*i:]))
	}
	return data, nil
}
