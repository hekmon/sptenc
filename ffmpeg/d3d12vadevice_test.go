package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

// fakeD3D12VADevicesEnv holds what fakeFFmpegD3D12VA prints when it opens each GPU, from the index 0, separated by
// \x1f: one that holds fakeD3D12VADeviceFails fails after it. An index past them is the default GPU, opened
// without a word.
const (
	fakeD3D12VADevicesEnv  = "SPTENC_TEST_FAKE_D3D12VA_DEVICES"
	fakeD3D12VADeviceFails = "Device creation failed: -22."
)

// What ffmpeg 9.1 prints of an RTX 5090 and of the software adapter Windows lists after it.
const (
	d3d12vaRealDevice     = "[D3D12VA @ 000001fe4698f840] Using device 10de:2b85 (NVIDIA GeForce RTX 5090)."
	d3d12vaSoftwareDevice = "[D3D12VA @ 0000027ea5979380] Using device 1414:008c (Microsoft Basic Render Driver).\n" + fakeD3D12VADeviceFails
)

// runFakeD3D12VADevice opens the GPU of an index as fakeD3D12VADevicesEnv says.
func runFakeD3D12VADevice(index string) int {
	devices := strings.Split(os.Getenv(fakeD3D12VADevicesEnv), "\x1f")
	i, err := strconv.Atoi(index)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if i >= 0 && i < len(devices) {
		fmt.Fprintln(os.Stderr, devices[i])
		if strings.Contains(devices[i], fakeD3D12VADeviceFails) {
			return 234
		}
	}
	fmt.Fprintln(os.Stderr, "Output #0, null, to 'pipe:':")
	return 0
}

// TestCheckD3D12VADevice opens GPUs through a stand-in for ffmpeg, on every machine. An index that ffmpeg opens
// without naming a GPU is refused, with the GPUs it opens, when the first one is named, and without those it names and can
// not open, whatever comes after them; an index it names passes, even if it can not be opened, and so does every index of an ffmpeg that names none, or that fails without a
// name. The index 0 is not asked.
func TestCheckD3D12VADevice(t *testing.T) {
	both := []string{d3d12vaRealDevice, d3d12vaSoftwareDevice}
	const list = "give one of 0 (NVIDIA GeForce RTX 5090)"
	for _, tc := range []struct {
		name     string
		device   int
		devices  []string
		want     string // of the error, none when empty
		commands int
	}{
		{name: "the first", device: 0, devices: both, commands: 0},
		{name: "one that exists", device: 1, devices: []string{d3d12vaRealDevice, d3d12vaRealDevice}, commands: 1},
		{name: "one that can not be opened", device: 1, devices: both, commands: 1},
		{name: "one after the last", device: 2, devices: both, want: "Windows has no GPU of index 2, and ffmpeg would use another one: " + list, commands: 3},
		{name: "one further", device: 9, devices: both, want: "Windows has no GPU of index 9, and ffmpeg would use another one: " + list, commands: 4},
		{name: "a negative one", device: -1, devices: both, want: "Windows has no GPU of index -1, and ffmpeg would use another one: " + list, commands: 4},
		{name: "a GPU after the software one", device: 9, devices: []string{d3d12vaRealDevice, d3d12vaSoftwareDevice, d3d12vaRealDevice},
			want: "Windows has no GPU of index 9, and ffmpeg would use another one: " + list + ", 2 (NVIDIA GeForce RTX 5090)", commands: 5},
		{name: "the software one alone", device: 1, devices: []string{d3d12vaSoftwareDevice},
			want: "Windows has no GPU of index 1, and ffmpeg would use another one: ffmpeg can open none of those it has", commands: 2},
		{name: "an ffmpeg naming no GPU", device: 9, devices: []string{""}, commands: 2},
		{name: "an ffmpeg that fails", device: 1, devices: []string{d3d12vaRealDevice, "Unrecognized hwaccel. " + fakeD3D12VADeviceFails}, commands: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := useFakeD3D12VA(t, "", "", "")
			t.Setenv(fakeD3D12VADevicesEnv, strings.Join(tc.devices, "\x1f"))
			err := CheckD3D12VADevice(t.Context(), tc.device, nil)
			if got := fmt.Sprint(err); (err != nil) != (tc.want != "") || err != nil && got != tc.want {
				t.Errorf("want the error %q, got %v", tc.want, err)
			}
			if commands, _ := fakeD3D12VACommands(t, fake); len(commands) != tc.commands {
				t.Errorf("want %d commands, got\n%s", tc.commands, strings.Join(commands, "\n"))
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		useFakeD3D12VA(t, "", "", "")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := CheckD3D12VADevice(ctx, 9, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("want the cancellation, got %v", err)
		}
	})
}
