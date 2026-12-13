//go:build linux

package hid

import (
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestHIDIOCFeature(t *testing.T) {
	if got, want := hidIOCFeature(0x06, 65), uintptr(0xc0414806); got != want {
		t.Errorf("hidIOCFeature(0x06, 65) = %#x, want %#x", got, want)
	}

	if got, want := hidIOCFeature(0x07, 65), uintptr(0xc0414807); got != want {
		t.Errorf("hidIOCFeature(0x07, 65) = %#x, want %#x", got, want)
	}
}

func TestLinuxSendFeatureReportCompletion(t *testing.T) {
	original := linuxSetFeature

	t.Cleanup(func() { linuxSetFeature = original })

	// The file only supplies a stable fd; all ioctls are mocked.
	file, err := os.CreateTemp(t.TempDir(), "feature")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = file.Close() })

	device := &Device{file: file}

	calls := 0
	linuxSetFeature = func(_ int, _ []byte) (uintptr, error) {
		calls++

		return 0, nil
	}

	for _, empty := range [][]byte{nil, {}} {
		if err := device.SendFeatureReport(empty); err == nil {
			t.Fatalf("SendFeatureReport(%v) succeeded, want error", empty)
		}
	}

	if calls != 0 {
		t.Fatalf("empty reports made %d ioctl calls", calls)
	}

	for _, id := range []byte{0, 5} {
		for _, tt := range []struct {
			name string
			n    uintptr
			err  error
			want error
		}{
			{"complete", 4, nil, nil},
			{"zero", 0, nil, io.ErrShortWrite},
			{"short", 3, nil, io.ErrShortWrite},
			{"overreported", 5, nil, io.ErrShortWrite},
			{"errno", 4, unix.EIO, unix.EIO},
		} {
			t.Run(tt.name+"-ID"+string(rune('0'+id)), func(t *testing.T) {
				report := []byte{id, 0x10, 0x20, 0x30}
				calls := 0
				linuxSetFeature = func(fd int, got []byte) (uintptr, error) {
					calls++

					if fd != int(file.Fd()) || !slices.Equal(got, report) {
						t.Fatalf("feature request: fd=%d report=%v", fd, got)
					}

					return tt.n, tt.err
				}

				if err := device.SendFeatureReport(report); !errors.Is(err, tt.want) {
					t.Fatalf("SendFeatureReport()=%v, want %v", err, tt.want)
				}

				if calls != 1 {
					t.Fatalf("ioctl calls=%d, want 1", calls)
				}
			})
		}
	}
}
