package hid

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsPartialDescriptorsPreserveUsage(t *testing.T) {
	originalAttributes, originalString := windowsGetAttributes, windowsGetString
	originalPreparsed, originalFree, originalCaps := windowsGetPreparsedData, windowsFreePreparsedData, windowsGetCaps

	t.Cleanup(func() {
		windowsGetAttributes, windowsGetString = originalAttributes, originalString
		windowsGetPreparsedData, windowsFreePreparsedData, windowsGetCaps = originalPreparsed, originalFree, originalCaps
	})

	windowsGetAttributes = func(windows.Handle) (*_HIDD_ATTRIBUTES, error) {
		return &_HIDD_ATTRIBUTES{VendorID: 0x1050, ProductID: 0x0407}, nil
	}
	windowsGetString = func(_ windows.Handle, proc *windows.LazyProc) (string, error) {
		switch proc {
		case procHidD_GetManufacturerString:
			return "", windows.ERROR_GEN_FAILURE
		case procHidD_GetProductString:
			return "Security Key", nil
		case procHidD_GetSerialNumberString:
			return "", nil
		default:
			t.Fatalf("unexpected HID string procedure: %v", proc)
			return "", nil
		}
	}
	windowsGetPreparsedData = func(windows.Handle) (_PHIDP_PREPARSED_DATA, error) { return 1, nil }
	freed := 0
	windowsFreePreparsedData = func(_PHIDP_PREPARSED_DATA) error { freed++; return nil }
	windowsGetCaps = func(_PHIDP_PREPARSED_DATA) (*_HIDP_CAPS, error) { return &_HIDP_CAPS{UsagePage: 0xf1d0, Usage: 1}, nil }

	var info DeviceInfo
	if err := fillWindowsDeviceInfo(&info, 1); err != nil {
		t.Fatal(err)
	}

	if info.UsagePage != 0xf1d0 || info.Usage != 1 || freed != 1 || *info.VendorID.Value != 0x1050 || *info.ProductID.Value != 0x0407 {
		t.Fatalf("lost metadata or leaked preparsed data: %#v, frees=%d", info, freed)
	}

	if !errors.Is(info.MfrStr.Err, windows.ERROR_GEN_FAILURE) {
		t.Fatalf("manufacturer = %#v", info.MfrStr)
	}

	if info.ProductStr.Value == nil || *info.ProductStr.Value != "Security Key" || info.SerialNbr.Value == nil || *info.SerialNbr.Value != "" {
		t.Fatalf("other strings = %#v / %#v", info.ProductStr, info.SerialNbr)
	}

	windowsGetAttributes = func(windows.Handle) (*_HIDD_ATTRIBUTES, error) { return nil, windows.ERROR_DEVICE_NOT_CONNECTED }

	info = DeviceInfo{}
	if err := fillWindowsDeviceInfo(&info, 1); err != nil {
		t.Fatal(err)
	}

	if info.VendorID.Err == nil || info.ProductID.Err == nil || info.UsagePage != 0xf1d0 || info.ProductStr.Value == nil || freed != 2 {
		t.Fatalf("attributes failure lost independent observations: %#v", info)
	}

	windowsGetCaps = func(_PHIDP_PREPARSED_DATA) (*_HIDP_CAPS, error) {
		return nil, windows.ERROR_DEVICE_NOT_CONNECTED
	}

	info = DeviceInfo{}
	if err := fillWindowsDeviceInfo(&info, 1); !errors.Is(err, windows.ERROR_DEVICE_NOT_CONNECTED) {
		t.Fatalf("capabilities error = %v", err)
	}

	if info.ProductStr.Value == nil || *info.ProductStr.Value != "Security Key" || freed != 3 {
		t.Fatalf("capabilities failure discarded descriptors or leaked preparsed data: %#v, frees=%d", info, freed)
	}
}

func TestGetHidGuid(t *testing.T) {
	guid, err := getHidGuid()
	if err != nil {
		t.Fatal(err)
	}

	if guid == nil {
		t.Fatal("getHidGuid returned nil")
	}

	if *guid == (windows.GUID{}) {
		t.Fatal("getHidGuid returned an empty GUID")
	}
}

func TestReadRespectsTransferredLength(t *testing.T) {
	originalRead, originalResult := windowsReadFile, windowsGetOverlappedResult

	t.Cleanup(func() {
		windowsReadFile, windowsGetOverlappedResult = originalRead, originalResult
	})

	for _, tc := range []struct {
		name         string
		report, want []byte
	}{
		{"short unnumbered", []byte{0, 1, 2}, []byte{1, 2}},
		{"short numbered", []byte{3, 4}, []byte{3, 4}},
		{"full unnumbered", []byte{0, 1, 2, 3, 4}, []byte{1, 2, 3, 4}},
		{"full numbered", []byte{3, 4, 5, 6, 7}, []byte{3, 4, 5, 6, 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			windowsReadFile = func(_ windows.Handle, buf []byte, _ *uint32, ov *windows.Overlapped) error {
				copy(buf, tc.report)

				if err := windows.SetEvent(ov.HEvent); err != nil {
					return err
				}

				return windows.ERROR_IO_PENDING
			}
			windowsGetOverlappedResult = func(_ windows.Handle, _ *windows.Overlapped, done *uint32, _ bool) error {
				*done = uint32(len(tc.report))

				return nil
			}

			device := &Device{hFile: 1, inputReportByteLength: 5, readTimeout: 1000}
			buf := bytes.Repeat([]byte{0xcc}, 6)

			n, err := device.Read(context.Background(), buf)
			if err != nil {
				t.Fatal(err)
			}

			if n != len(tc.want) || !bytes.Equal(buf[:n], tc.want) || buf[n] != 0xcc {
				t.Fatalf("read %d bytes into %x, want %x and untouched trailing bytes", n, buf, tc.want)
			}
		})
	}
}

func TestReadCancellationCallsCancelIoEx(t *testing.T) {
	originalReadFile := windowsReadFile
	originalCancelIoEx := windowsCancelIoEx

	t.Cleanup(func() {
		windowsReadFile = originalReadFile
		windowsCancelIoEx = originalCancelIoEx
	})

	started := make(chan struct{})
	release := make(chan struct{})
	cancelCalled := make(chan *windows.Overlapped, 1)
	windowsReadFile = func(_ windows.Handle, _ []byte, _ *uint32, _ *windows.Overlapped) error {
		close(started)
		<-release

		return windows.ERROR_OPERATION_ABORTED
	}
	windowsCancelIoEx = func(_ windows.Handle, overlapped *windows.Overlapped) error {
		cancelCalled <- overlapped
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	device := &Device{hFile: 1, inputReportByteLength: 64, readTimeout: windows.INFINITE}

	done := make(chan error, 1)
	go func() {
		_, err := device.Read(ctx, make([]byte, 64))
		done <- err
	}()

	<-started
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Read did not return after cancellation")
	}

	select {
	case overlapped := <-cancelCalled:
		if overlapped == nil {
			t.Fatal("CancelIoEx was called without the operation's OVERLAPPED")
		}
	case <-time.After(time.Second):
		t.Fatal("CancelIoEx was not called")
	}

	close(release)
}

func TestWriteReturnsCallerByteCount(t *testing.T) {
	originalWrite, originalResult := windowsWriteFile, windowsGetOverlappedResult

	t.Cleanup(func() {
		windowsWriteFile, windowsGetOverlappedResult = originalWrite, originalResult
	})

	var written []byte

	windowsWriteFile = func(_ windows.Handle, buf []byte, _ *uint32, _ *windows.Overlapped) error {
		written = append([]byte(nil), buf...)

		return windows.ERROR_IO_PENDING
	}
	windowsGetOverlappedResult = func(_ windows.Handle, _ *windows.Overlapped, done *uint32, _ bool) error {
		*done = uint32(len(written))

		return nil
	}

	device := &Device{hFile: 1, outputReportByteLength: 4}

	n, err := device.Write(t.Context(), []byte{0, 1})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got, want := n, 2; got != want {
		t.Errorf("got %d bytes, want %d", got, want)
	}

	if got, want := written, []byte{0, 1, 0, 0}; !bytes.Equal(got, want) {
		t.Errorf("got native buffer %v, want %v", got, want)
	}
}

func TestWriteFailureReturnsZeroBytes(t *testing.T) {
	originalWrite := windowsWriteFile

	t.Cleanup(func() {
		windowsWriteFile = originalWrite
	})

	windowsWriteFile = func(windows.Handle, []byte, *uint32, *windows.Overlapped) error {
		return windows.ERROR_GEN_FAILURE
	}

	device := &Device{hFile: 1, outputReportByteLength: 4}

	n, err := device.Write(t.Context(), []byte{0, 1})
	if err, target := err, windows.ERROR_GEN_FAILURE; !errors.Is(err, target) {
		t.Fatalf("got error %v, want errors.Is(error, %#v)", err, target)
	}

	if got, want := n, 0; got != want {
		t.Errorf("got %d bytes, want %d", got, want)
	}
}

func TestGetFeatureReportRejectsUnusableBuffer(t *testing.T) {
	tests := []struct {
		name          string
		featureLength uint16
		report        []byte
		want          error
	}{
		{
			name:          "nil report",
			featureLength: 4,
			report:        nil,
			want:          ErrEmptyFeatureReport,
		},
		{
			name:          "empty report",
			featureLength: 4,
			report:        []byte{},
			want:          ErrEmptyFeatureReport,
		},
		{
			name:          "device without feature reports",
			featureLength: 0,
			report:        []byte{0, 0},
			want:          ErrNoFeatureReports,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			device := &Device{hFile: 1, featureReportByteLength: tt.featureLength}

			n, err := device.GetFeatureReport(tt.report)
			if err, target := err, tt.want; !errors.Is(err, target) {
				t.Fatalf("got error %v, want errors.Is(error, %#v)", err, target)
			}

			if got, want := n, 0; got != want {
				t.Errorf("got %d bytes, want %d", got, want)
			}
		})
	}
}

func TestGetFeatureReportReturnsTransferredLength(t *testing.T) {
	originalControl, originalResult := windowsDeviceIoControl, windowsGetOverlappedResult

	t.Cleanup(func() {
		windowsDeviceIoControl, windowsGetOverlappedResult = originalControl, originalResult
	})

	for _, tc := range []struct {
		name   string
		id     byte
		native []byte // buffer contents after the request
		done   uint32
		size   int // caller's buffer
		want   []byte
	}{
		{"short numbered", 1, []byte{1, 2, 3}, 3, 5, []byte{1, 2, 3}},
		{"full numbered", 1, []byte{1, 2, 3, 4, 5}, 5, 5, []byte{1, 2, 3, 4, 5}},
		{"stale ID", 1, []byte{2, 7, 8}, 3, 5, []byte{2, 7, 8}},
		{"numbered reply with zero ID", 1, []byte{0, 7, 8}, 3, 5, []byte{0, 7, 8}},
		{"short unnumbered", 0, []byte{0, 2, 3}, 2, 5, []byte{0, 2, 3}},
		{"full unnumbered", 0, []byte{0, 2, 3, 4, 5}, 4, 5, []byte{0, 2, 3, 4, 5}},
		{"count includes zero ID", 0, []byte{0, 2, 3, 4, 5}, 5, 5, []byte{0, 2, 3, 4, 5}},
		{"small caller buffer", 1, []byte{1, 2, 3, 4, 5}, 5, 2, []byte{1, 2}},
		{"empty reply", 1, nil, 0, 5, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			windowsDeviceIoControl = func(_ windows.Handle, code uint32, in *byte, inSize uint32, out *byte, outSize uint32, _ *uint32, ov *windows.Overlapped) error {
				if code != _IOCTL_HID_GET_FEATURE || in != nil || inSize != 0 || outSize != 5 || *out != tc.id || ov == nil {
					t.Errorf("unexpected request: code=%#x sizes=%d/%d id=%d", code, inSize, outSize, *out)
				}

				copy(unsafe.Slice(out, outSize), tc.native)

				return windows.ERROR_IO_PENDING
			}
			windowsGetOverlappedResult = func(_ windows.Handle, _ *windows.Overlapped, done *uint32, _ bool) error {
				*done = tc.done

				return nil
			}

			device := &Device{hFile: 1, featureReportByteLength: 5}
			report := bytes.Repeat([]byte{0xcc}, tc.size+1)
			report[0] = tc.id

			n, err := device.GetFeatureReport(report[:tc.size])
			if err != nil {
				t.Fatal(err)
			}

			if n != len(tc.want) || !bytes.Equal(report[:n], tc.want) {
				t.Fatalf("got %d bytes in %x, want %x", n, report, tc.want)
			}

			if n > 0 && report[n] != 0xcc {
				t.Errorf("bytes after the reply were changed: %x", report)
			}
		})
	}
}

func TestGetFeatureReportFailureKeepsNativeError(t *testing.T) {
	originalControl, originalResult := windowsDeviceIoControl, windowsGetOverlappedResult

	t.Cleanup(func() {
		windowsDeviceIoControl, windowsGetOverlappedResult = originalControl, originalResult
	})

	for _, tc := range []struct {
		name           string
		submit, result error
	}{
		{"on submission", windows.ERROR_GEN_FAILURE, nil},
		{"on completion", windows.ERROR_IO_PENDING, windows.ERROR_GEN_FAILURE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			windowsDeviceIoControl = func(windows.Handle, uint32, *byte, uint32, *byte, uint32, *uint32, *windows.Overlapped) error {
				return tc.submit
			}
			windowsGetOverlappedResult = func(windows.Handle, *windows.Overlapped, *uint32, bool) error {
				return tc.result
			}

			device := &Device{hFile: 1, featureReportByteLength: 5}

			n, err := device.GetFeatureReport([]byte{1, 0, 0})
			if n != 0 || !errors.Is(err, windows.ERROR_GEN_FAILURE) {
				t.Fatalf("got %d, %v, want 0 and ERROR_GEN_FAILURE", n, err)
			}
		})
	}
}

func TestWriteRejectsOversizedReport(t *testing.T) {
	originalWrite := windowsWriteFile

	t.Cleanup(func() {
		windowsWriteFile = originalWrite
	})

	windowsWriteFile = func(windows.Handle, []byte, *uint32, *windows.Overlapped) error {
		t.Error("oversized report reached WriteFile")

		return windows.ERROR_GEN_FAILURE
	}

	device := &Device{hFile: 1, outputReportByteLength: 4}

	n, err := device.Write(t.Context(), []byte{0, 1, 2, 3, 4})
	if err, target := err, ErrReportTooLarge; !errors.Is(err, target) {
		t.Fatalf("got error %v, want errors.Is(error, %#v)", err, target)
	}

	if got, want := n, 0; got != want {
		t.Errorf("got %d bytes, want %d", got, want)
	}
}

func TestSendFeatureReportRejectsUnusableReport(t *testing.T) {
	tests := []struct {
		name          string
		featureLength uint16
		report        []byte
		want          error
	}{
		{
			name:          "oversized report",
			featureLength: 4,
			report:        []byte{0, 1, 2, 3, 4},
			want:          ErrReportTooLarge,
		},
		{
			name:          "device without feature reports",
			featureLength: 0,
			report:        []byte{0, 1},
			want:          ErrNoFeatureReports,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			device := &Device{hFile: 1, featureReportByteLength: tt.featureLength}

			err := device.SendFeatureReport(tt.report)
			if err, target := err, tt.want; !errors.Is(err, target) {
				t.Errorf("got error %v, want errors.Is(error, %#v)", err, target)
			}
		})
	}
}

func TestSendFeatureReportPadsToReportLength(t *testing.T) {
	originalControl, originalResult := windowsDeviceIoControl, windowsGetOverlappedResult

	t.Cleanup(func() {
		windowsDeviceIoControl, windowsGetOverlappedResult = originalControl, originalResult
	})

	var sent []byte

	windowsDeviceIoControl = func(_ windows.Handle, code uint32, in *byte, inSize uint32, out *byte, outSize uint32, _ *uint32, ov *windows.Overlapped) error {
		if code != _IOCTL_HID_SET_FEATURE || out != nil || outSize != 0 || ov == nil {
			t.Errorf("unexpected request: code=%#x out=%d", code, outSize)
		}

		sent = bytes.Clone(unsafe.Slice(in, inSize))

		return windows.ERROR_IO_PENDING
	}
	// The count of a request without an output buffer says nothing.
	windowsGetOverlappedResult = func(_ windows.Handle, _ *windows.Overlapped, done *uint32, _ bool) error {
		*done = 0

		return nil
	}

	device := &Device{hFile: 1, featureReportByteLength: 5}

	if err := device.SendFeatureReport([]byte{2, 7}); err != nil {
		t.Fatal(err)
	}

	if want := []byte{2, 7, 0, 0, 0}; !bytes.Equal(sent, want) {
		t.Errorf("got native buffer %x, want %x", sent, want)
	}
}

func TestSendFeatureReportFailureKeepsNativeError(t *testing.T) {
	originalControl, originalResult := windowsDeviceIoControl, windowsGetOverlappedResult

	t.Cleanup(func() {
		windowsDeviceIoControl, windowsGetOverlappedResult = originalControl, originalResult
	})

	for _, tc := range []struct {
		name           string
		submit, result error
	}{
		{"on submission", windows.ERROR_GEN_FAILURE, nil},
		{"on completion", windows.ERROR_IO_PENDING, windows.ERROR_GEN_FAILURE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			windowsDeviceIoControl = func(windows.Handle, uint32, *byte, uint32, *byte, uint32, *uint32, *windows.Overlapped) error {
				return tc.submit
			}
			windowsGetOverlappedResult = func(windows.Handle, *windows.Overlapped, *uint32, bool) error {
				return tc.result
			}

			device := &Device{hFile: 1, featureReportByteLength: 5}

			err := device.SendFeatureReport([]byte{2, 7})
			if !errors.Is(err, windows.ERROR_GEN_FAILURE) {
				t.Fatalf("got %v, want ERROR_GEN_FAILURE", err)
			}

			// A program may ask for the code itself.
			var errno windows.Errno
			if !errors.As(err, &errno) || errno != windows.ERROR_GEN_FAILURE {
				t.Errorf("error %v does not carry the Win32 code", err)
			}
		})
	}
}

func TestParseWindowsUSBParent(t *testing.T) {
	for _, tc := range []struct {
		id             string
		usb, composite bool
		interfaceNbr   int
	}{
		{`USB\VID_37D7&PID_2401&MI_02\7&1a2b3c&0&0002`, true, true, 2},
		{`usb\vid_37d7&pid_2401&mi_0a\7&1a2b3c&0&000a`, true, true, 10},
		{`USB\VID_0483&PID_5720\5&2c0e8c1&0&2`, true, false, 0},
		{`USB\VID_37D7&PID_2401&MI_`, true, true, -1},
		{`USB\VID_37D7&PID_2401&MI_ZZ\7`, true, true, -1},
		{`BTHLEDEVICE\{00001812-0000-1000-8000-00805F9B34FB}_DEV_VID&02045E\8&1`, false, false, -1},
		{``, false, false, -1},
	} {
		usb, composite, interfaceNbr := parseWindowsUSBParent(tc.id)
		if usb != tc.usb || composite != tc.composite || interfaceNbr != tc.interfaceNbr {
			t.Errorf("%q = %v, %v, %d", tc.id, usb, composite, interfaceNbr)
		}
	}
}

func TestCloseWaitsForPendingIO(t *testing.T) {
	for _, op := range []string{"read", "write", "get feature", "send feature"} {
		t.Run(op, func(t *testing.T) {
			originalRead, originalWrite := windowsReadFile, windowsWriteFile
			originalCancel, originalResult, originalClose := windowsCancelIoEx, windowsGetOverlappedResult, windowsCloseHandle
			originalControl := windowsDeviceIoControl

			t.Cleanup(func() {
				windowsReadFile, windowsWriteFile = originalRead, originalWrite
				windowsCancelIoEx, windowsGetOverlappedResult, windowsCloseHandle = originalCancel, originalResult, originalClose
				windowsDeviceIoControl = originalControl
			})

			started := make(chan *windows.Overlapped, 1)
			cancelled := make(chan struct{}, 1)
			drained := make(chan struct{})
			closed := make(chan struct{}, 1)

			var finish sync.Once

			t.Cleanup(func() { finish.Do(func() { close(drained) }) })

			begin := func(_ windows.Handle, _ []byte, _ *uint32, ov *windows.Overlapped) error {
				started <- ov
				return windows.ERROR_IO_PENDING
			}
			windowsReadFile, windowsWriteFile = begin, begin
			windowsDeviceIoControl = func(h windows.Handle, _ uint32, _ *byte, _ uint32, _ *byte, _ uint32, done *uint32, ov *windows.Overlapped) error {
				return begin(h, nil, done, ov)
			}
			windowsGetOverlappedResult = func(windows.Handle, *windows.Overlapped, *uint32, bool) error {
				<-drained
				return windows.ERROR_OPERATION_ABORTED
			}
			windowsCloseHandle = func(windows.Handle) error {
				closed <- struct{}{}
				return nil
			}
			windowsCancelIoEx = func(_ windows.Handle, ov *windows.Overlapped) error {
				if ov != nil {
					return errors.New("expected Close to cancel all operations")
				}

				cancelled <- struct{}{}

				return nil
			}

			device := &Device{hFile: 1, inputReportByteLength: 8, outputReportByteLength: 8, featureReportByteLength: 8, readTimeout: windows.INFINITE}

			run := device.Read

			switch op {
			case "write":
				run = device.Write
			case "get feature":
				run = func(_ context.Context, p []byte) (int, error) { return device.GetFeatureReport(p) }
			case "send feature":
				run = func(_ context.Context, p []byte) (int, error) { return 0, device.SendFeatureReport(p) }
			}

			ioDone := make(chan error, 1)

			go func() {
				_, err := run(t.Context(), []byte{0, 1})
				ioDone <- err
			}()

			var ov *windows.Overlapped
			select {
			case ov = <-started:
			case <-time.After(time.Second):
				t.Fatal("I/O was not submitted")
			}

			closeDone := make(chan error, 1)
			go func() { closeDone <- device.Close() }()

			select {
			case <-cancelled:
			case <-time.After(time.Second):
				t.Fatal("Close did not request cancellation")
			}

			if err := windows.SetEvent(ov.HEvent); err != nil {
				t.Fatal(err)
			}

			select {
			case <-closed:
				t.Error("Close released the handle before I/O completed")
			case <-time.After(20 * time.Millisecond):
			}

			finish.Do(func() { close(drained) })

			select {
			case err := <-ioDone:
				if !errors.Is(err, ErrDeviceClosed) {
					t.Errorf("pending I/O returned %v, want ErrDeviceClosed", err)
				}
			case <-time.After(time.Second):
				t.Fatal("cancelled I/O did not finish")
			}

			select {
			case err := <-closeDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("Close did not return after I/O finished")
			}

			if _, err := run(t.Context(), []byte{0, 1}); !errors.Is(err, ErrDeviceClosed) {
				t.Errorf("I/O after Close returned %v, want ErrDeviceClosed", err)
			}
		})
	}
}

func TestCancelDuringSubmissionReturnsContextError(t *testing.T) {
	for _, op := range []string{"read", "write"} {
		t.Run(op, func(t *testing.T) {
			originalRead, originalWrite := windowsReadFile, windowsWriteFile
			originalCancel, originalResult, originalClose := windowsCancelIoEx, windowsGetOverlappedResult, windowsCloseHandle

			t.Cleanup(func() {
				windowsReadFile, windowsWriteFile = originalRead, originalWrite
				windowsCancelIoEx, windowsGetOverlappedResult, windowsCloseHandle = originalCancel, originalResult, originalClose
			})

			ctx, cancel := context.WithCancel(t.Context())

			var pending atomic.Bool

			missed := make(chan struct{}, 1)
			aborted := make(chan struct{})

			// The caller's cancellation arrives before the request exists.
			begin := func(windows.Handle, []byte, *uint32, *windows.Overlapped) error {
				cancel()
				<-missed
				pending.Store(true)

				return windows.ERROR_IO_PENDING
			}
			windowsReadFile, windowsWriteFile = begin, begin
			windowsCancelIoEx = func(_ windows.Handle, ov *windows.Overlapped) error {
				if !pending.CompareAndSwap(true, false) {
					select {
					case missed <- struct{}{}:
					default:
					}

					return windows.ERROR_NOT_FOUND
				}

				close(aborted)

				return windows.SetEvent(ov.HEvent)
			}
			windowsGetOverlappedResult = func(windows.Handle, *windows.Overlapped, *uint32, bool) error {
				<-aborted
				return windows.ERROR_OPERATION_ABORTED
			}
			windowsCloseHandle = func(windows.Handle) error { return nil }

			device := &Device{hFile: 1, inputReportByteLength: 8, outputReportByteLength: 8, readTimeout: windows.INFINITE}

			run := device.Read
			if op == "write" {
				run = device.Write
			}

			if _, err := run(ctx, []byte{0, 1}); !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v, want context.Canceled", err)
			}

			select {
			case <-aborted:
			case <-time.After(time.Second):
				t.Fatal("request was left pending")
			}

			// Close waits for the request to release the device.
			if err := device.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAbortedWriteReportsContextError(t *testing.T) {
	originalWrite, originalCancel, originalResult := windowsWriteFile, windowsCancelIoEx, windowsGetOverlappedResult

	t.Cleanup(func() {
		windowsWriteFile, windowsCancelIoEx, windowsGetOverlappedResult = originalWrite, originalCancel, originalResult
	})

	ctx, cancel := context.WithCancel(t.Context())

	windowsWriteFile = func(windows.Handle, []byte, *uint32, *windows.Overlapped) error {
		cancel()
		return windows.ERROR_IO_PENDING
	}
	windowsCancelIoEx = func(windows.Handle, *windows.Overlapped) error { return nil }
	windowsGetOverlappedResult = func(windows.Handle, *windows.Overlapped, *uint32, bool) error {
		return windows.ERROR_OPERATION_ABORTED
	}

	device := &Device{hFile: 1, outputReportByteLength: 8}

	// Write itself may report the cancellation first, so ask the request.
	if r := device.write(ctx, make([]byte, 8), &windows.Overlapped{}); !errors.Is(r.err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", r.err)
	}
}

func TestCancelAfterCloseSkipsHandle(t *testing.T) {
	originalCancel, originalClose := windowsCancelIoEx, windowsCloseHandle

	t.Cleanup(func() { windowsCancelIoEx, windowsCloseHandle = originalCancel, originalClose })

	windowsCancelIoEx = func(windows.Handle, *windows.Overlapped) error { return nil }
	windowsCloseHandle = func(windows.Handle) error { return nil }

	device := &Device{hFile: 1}
	if err := device.Close(); err != nil {
		t.Fatal(err)
	}

	windowsCancelIoEx = func(windows.Handle, *windows.Overlapped) error {
		t.Error("cancellation used a closed handle")
		return nil
	}

	device.cancel(&windows.Overlapped{})
}
