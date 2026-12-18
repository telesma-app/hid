//go:build linux

package hid

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestWriteLinuxWaitsForWritableAndHonorsCancel(t *testing.T) {
	var fds [2]int
	if err := unix.Pipe2(fds[:], unix.O_NONBLOCK|unix.O_CLOEXEC); err != nil {
		t.Fatalf("pipe2: %v", err)
	}
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])

	// Fill the pipe buffer until writes return EAGAIN.
	chunk := make([]byte, 4096)
	for {
		_, err := unix.Write(fds[1], chunk)
		if errors.Is(err, unix.EAGAIN) {
			break
		}
		if err != nil {
			t.Fatalf("fill pipe: %v", err)
		}
	}

	// Context cancellation unblocks writeLinux while waiting on POLLOUT.
	cancelCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := writeLinux(cancelCtx, fds[1], []byte{1, 2}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("writeLinux cancel err = %v, want context.DeadlineExceeded", err)
	}

	// Draining the pipe lets writeLinux complete after EAGAIN.
	done := make(chan error, 1)
	go func() {
		n, err := writeLinux(context.Background(), fds[1], []byte{0xaa, 0xbb})
		if err == nil && n != 2 {
			err = errors.New("short write")
		}
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	drain := make([]byte, 65536)
	if _, err := unix.Read(fds[0], drain); err != nil {
		t.Fatalf("drain pipe: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("writeLinux after drain: %v", err)
	}
}
