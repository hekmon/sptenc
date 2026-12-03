package transnetv2

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// The weights as committed: transnetv2.safetensors, 30,482,632 bytes, and its SHA-256.
const (
	committedWeightsSize   = 30_482_632
	committedWeightsSHA256 = "bb8c838811a5e52e23be70e2794646a758d2bf4dcbd110dec8211ae7b8cbefdf"
)

// rewriteSafetensors returns the weights with their header changed by edit, the data unchanged.
func rewriteSafetensors(t *testing.T, raw []byte, edit func(header map[string]json.RawMessage)) []byte {
	t.Helper()
	n := binary.LittleEndian.Uint64(raw[:8])
	var header map[string]json.RawMessage
	if err := json.Unmarshal(raw[8:8+n], &header); err != nil {
		t.Fatal(err)
	}
	edit(header)
	encoded, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]byte, 8, 8+len(encoded)+len(raw)-8-int(n))
	binary.LittleEndian.PutUint64(out, uint64(len(encoded)))
	out = append(out, encoded...)
	return append(out, raw[8+n:]...)
}

// editEntry changes the header entry of a tensor.
func editEntry(t *testing.T, header map[string]json.RawMessage, name string, edit func(*tensorEntry)) {
	t.Helper()
	var entry tensorEntry
	if err := json.Unmarshal(header[name], &entry); err != nil {
		t.Fatalf("%s: %s", name, err)
	}
	edit(&entry)
	encoded, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	header[name] = encoded
}

// TestWeightsEmbedded: the embedded weights are the committed file, whose SHA-256 is the one
// recorded in the tags and printed by --version.
func TestWeightsEmbedded(t *testing.T) {
	sum := sha256.Sum256(weights)
	if got := hex.EncodeToString(sum[:]); got != committedWeightsSHA256 || WeightsSHA256 != committedWeightsSHA256 {
		t.Errorf("embedded weights SHA-256 %s, WeightsSHA256 %s, committed %s", got, WeightsSHA256, committedWeightsSHA256)
	}
	if len(weights) != committedWeightsSize {
		t.Errorf("embedded weights of %d bytes, committed %d", len(weights), committedWeightsSize)
	}
	onDisk, err := os.ReadFile("transnetv2.safetensors")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(onDisk, weights) {
		t.Error("the embedded weights are not the bytes of transnetv2.safetensors")
	}
}

// TestWeightsLoading: every tensor the network uses must be in the weights, float32, with its
// shape; the others are ignored.
func TestWeightsLoading(t *testing.T) {
	if _, err := newNetwork(weights); err != nil {
		t.Fatalf("the embedded weights: %s", err)
	}
	st, err := parseSafetensors(weights)
	if err != nil {
		t.Fatal(err)
	}
	var used []string
	for name, entry := range st.entries {
		// the network computes the single-frame head alone, and does no training
		if entry.Dtype == "F32" && !strings.HasPrefix(name, "cls_layer2.") {
			used = append(used, name)
		}
	}
	slices.Sort(used)
	if len(used) != 82 {
		t.Errorf("%d float32 tensors outside cls_layer2, expected 82", len(used))
	}
	// each one missing, the loading fails and names it
	for _, name := range used {
		raw := rewriteSafetensors(t, weights, func(header map[string]json.RawMessage) { delete(header, name) })
		if _, err := newNetwork(raw); err == nil || !strings.Contains(err.Error(), name+" missing") {
			t.Errorf("without %s: expected it named missing, got %v", name, err)
		}
	}
	for _, tc := range []struct {
		name, tensor string
		edit         func(*tensorEntry)
		want         string
	}{
		{"another dtype", "cls_layer1.bias", func(e *tensorEntry) { e.Dtype = "F64" }, "cls_layer1.bias is F64, not F32"},
		{"another dtype, same size", "fc1.bias", func(e *tensorEntry) { e.Dtype = "I32" }, "fc1.bias is I32, not F32"},
		{"another shape, same size", "SDDCNN.0.DDCNN.0.bn.weight", func(e *tensorEntry) { e.Shape = []int{32, 2} },
			"SDDCNN.0.DDCNN.0.bn.weight has the shape [32 2], not [64]"},
		{"another rank", "frame_sim_layer.fc.weight", func(e *tensorEntry) { e.Shape = []int{128, 101, 1} },
			"frame_sim_layer.fc.weight has the shape [128 101 1], not [128 101]"},
	} {
		raw := rewriteSafetensors(t, weights, func(header map[string]json.RawMessage) { editEntry(t, header, tc.tensor, tc.edit) })
		if _, err := newNetwork(raw); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: expected %q, got %v", tc.name, tc.want, err)
		}
	}
	// the tensors the network does not use, gone or added, change nothing
	raw := rewriteSafetensors(t, weights, func(header map[string]json.RawMessage) {
		for name := range header {
			var entry tensorEntry
			_ = json.Unmarshal(header[name], &entry)
			if strings.HasPrefix(name, "cls_layer2.") || entry.Dtype == "I64" {
				delete(header, name)
			}
		}
		header["extra.weight"] = header["cls_layer1.bias"]
	})
	if _, err := newNetwork(raw); err != nil {
		t.Errorf("without cls_layer2 and the int64 tensors, with an extra one: %s", err)
	}
}
