//go:build darwin

package hid

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

func TestDarwinDescriptorAvailability(t *testing.T) {
	original := ioHIDDeviceGetProperty

	t.Cleanup(func() { ioHIDDeviceGetProperty = original })

	ioHIDDeviceGetProperty = func(ioHIDDeviceRef, cfStringRef) cfTypeRef { return 0 }

	if got := numberDescriptor(1, "VendorID"); got.Value != nil || got.Err != nil {
		t.Fatalf("missing ID = %#v", got)
	}

	if got := stringDescriptor(1, "SerialNumber"); got.Value != nil || got.Err != nil {
		t.Fatalf("missing serial = %#v", got)
	}

	zero := cfNumber(0)
	defer cfRelease(cfTypeRef(zero))

	ioHIDDeviceGetProperty = func(ioHIDDeviceRef, cfStringRef) cfTypeRef { return cfTypeRef(zero) }

	if got := numberDescriptor(1, "VendorID"); got.Value == nil || *got.Value != 0 {
		t.Fatalf("read zero ID = %#v", got)
	}

	for _, text := range []string{"", "Security Key ✓"} {
		value := cfString(text)
		defer cfRelease(cfTypeRef(value))

		ioHIDDeviceGetProperty = func(ioHIDDeviceRef, cfStringRef) cfTypeRef { return cfTypeRef(value) }

		if got := stringDescriptor(1, "SerialNumber"); got.Value == nil || *got.Value != text {
			t.Fatalf("read serial = %#v, want %q", got, text)
		}
	}
}

func TestDarwinDescriptorConversionFailure(t *testing.T) {
	// CFString can contain unpaired UTF-16 surrogates. Exercise the actual
	// conversion, without pretending the native converter returned an error.
	library, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = purego.Dlclose(library) }()

	var createString func(cfAllocatorRef, *uint16, cfIndex) cfStringRef
	purego.RegisterLibFunc(&createString, library, "CFStringCreateWithCharacters")

	units := []uint16{0xd800}

	value := createString(kCFAllocatorDefault, &units[0], cfIndex(len(units)))
	defer cfRelease(cfTypeRef(value))

	original := ioHIDDeviceGetProperty

	t.Cleanup(func() { ioHIDDeviceGetProperty = original })

	ioHIDDeviceGetProperty = func(ioHIDDeviceRef, cfStringRef) cfTypeRef { return cfTypeRef(value) }

	got := stringDescriptor(1, "Product")
	if got.Err == nil || got.Err.Error() == "" {
		t.Fatalf("conversion failure = %#v", got)
	}
}

func TestInputReportCallbackPreservesLeadingZero(t *testing.T) {
	device := &Device{
		reports: make(chan []byte, 1),
	}
	callbackID := uintptr(deviceSeq.Add(1))
	registerDevice(callbackID, device)
	t.Cleanup(func() {
		unregisterDevice(callbackID)
	})

	report := make([]byte, 64)
	for i := range report {
		report[i] = byte(i)
	}

	// For an unnumbered report, the leading zero belongs to the payload.
	inputReportCallback(
		callbackID,
		kIOReturnSuccess,
		0,
		kIOHIDReportTypeInput,
		0,
		unsafe.Pointer(unsafe.SliceData(report)),
		cfIndex(len(report)),
	)

	select {
	case received := <-device.reports:
		if !slices.Equal(received, report) {
			t.Fatalf("received report = %v, want %v", received, report)
		}
	default:
		t.Fatal("input report callback did not enqueue the report")
	}
}

func TestDeviceWriteFormatsReportID(t *testing.T) {
	tests := []struct {
		name       string
		input      []byte
		wantID     cfIndex
		wantReport []byte
	}{
		{
			name:       "full unnumbered report",
			input:      []byte{0, 1, 2, 3, 4},
			wantID:     0,
			wantReport: []byte{1, 2, 3, 4},
		},
		{
			name:       "numbered report",
			input:      []byte{5, 1, 2, 3},
			wantID:     5,
			wantReport: []byte{5, 1, 2, 3},
		},
		{
			name:       "short unnumbered report is padded",
			input:      []byte{0, 1, 2},
			wantID:     0,
			wantReport: []byte{1, 2, 0, 0},
		},
		{
			name:       "long unnumbered report is kept whole",
			input:      []byte{0, 1, 2, 3, 4, 5},
			wantID:     0,
			wantReport: []byte{1, 2, 3, 4, 5},
		},
		{
			name:       "long numbered report is kept whole",
			input:      []byte{5, 1, 2, 3, 4},
			wantID:     5,
			wantReport: []byte{5, 1, 2, 3, 4},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotID, gotReport := prepareOutputReport(tt.input, 4)

			if gotID != tt.wantID {
				t.Errorf("report ID = %d, want %d", gotID, tt.wantID)
			}

			if !slices.Equal(gotReport, tt.wantReport) {
				t.Errorf("report = %v, want %v", gotReport, tt.wantReport)
			}
		})
	}
}

func TestDeviceSendFeatureReportFormatsReportID(t *testing.T) {
	original := ioHIDDeviceSetReport

	t.Cleanup(func() {
		ioHIDDeviceSetReport = original
	})

	type nativeCall struct {
		device     ioHIDDeviceRef
		reportType ioHIDReportType
		reportID   cfIndex
		data       []byte
		length     cfIndex
	}

	var got nativeCall

	ioHIDDeviceSetReport = func(device ioHIDDeviceRef, reportType ioHIDReportType, reportID cfIndex, data []byte, length cfIndex) ioReturn {
		got = nativeCall{
			device:     device,
			reportType: reportType,
			reportID:   reportID,
			data:       append([]byte(nil), data...),
			length:     length,
		}

		return kIOReturnSuccess
	}

	device := &Device{device: 0x1234}
	tests := []struct {
		name       string
		report     []byte
		wantID     cfIndex
		wantData   []byte
		wantLength cfIndex
	}{
		{
			name:       "unnumbered report",
			report:     []byte{0, 0x10, 0x20, 0x30},
			wantID:     0,
			wantData:   []byte{0x10, 0x20, 0x30},
			wantLength: 3,
		},
		{
			name:       "numbered report",
			report:     []byte{5, 0x10, 0x20, 0x30},
			wantID:     5,
			wantData:   []byte{5, 0x10, 0x20, 0x30},
			wantLength: 4,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got = nativeCall{}

			report := append([]byte(nil), tt.report...)

			if err := device.SendFeatureReport(report); err != nil {
				t.Fatal(err)
			}

			if got.device != ioHIDDeviceRef(0x1234) {
				t.Errorf("device = %#x, want %#x", got.device, ioHIDDeviceRef(0x1234))
			}

			if got.reportType != kIOHIDReportTypeFeature {
				t.Errorf("report type = %d, want %d", got.reportType, kIOHIDReportTypeFeature)
			}

			if got.reportID != tt.wantID {
				t.Errorf("report ID = %d, want %d", got.reportID, tt.wantID)
			}

			if !slices.Equal(got.data, tt.wantData) {
				t.Errorf("data = %v, want %v", got.data, tt.wantData)
			}

			if got.length != tt.wantLength {
				t.Errorf("length = %d, want %d", got.length, tt.wantLength)
			}
		})
	}
}

func TestDeviceGetFeatureReportFormatsReportID(t *testing.T) {
	original := ioHIDDeviceGetReport

	t.Cleanup(func() {
		ioHIDDeviceGetReport = original
	})

	type nativeCall struct {
		device       ioHIDDeviceRef
		reportType   ioHIDReportType
		reportID     cfIndex
		dataLength   int
		bufferLength cfIndex
	}

	var (
		got      nativeCall
		report   []byte
		response []byte
	)

	ioHIDDeviceGetReport = func(device ioHIDDeviceRef, reportType ioHIDReportType, reportID cfIndex, data []byte, length *cfIndex) ioReturn {
		got = nativeCall{
			device:       device,
			reportType:   reportType,
			reportID:     reportID,
			dataLength:   len(data),
			bufferLength: *length,
		}
		*length = cfIndex(copy(data, response))

		return kIOReturnSuccess
	}

	device := &Device{device: 0x1234}
	tests := []struct {
		name             string
		initial          []byte
		response         []byte
		wantID           cfIndex
		wantBufferLength cfIndex
		wantReport       []byte
		wantN            int
	}{
		{
			name:             "unnumbered report",
			initial:          []byte{0, 0, 0, 0, 0},
			response:         []byte{0x10, 0x20, 0x30},
			wantID:           0,
			wantBufferLength: 4,
			wantReport:       []byte{0, 0x10, 0x20, 0x30, 0},
			wantN:            4,
		},
		{
			name:             "numbered report",
			initial:          []byte{5, 0, 0, 0, 0},
			response:         []byte{5, 0x10, 0x20},
			wantID:           5,
			wantBufferLength: 5,
			wantReport:       []byte{5, 0x10, 0x20, 0, 0},
			wantN:            3,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got = nativeCall{}

			report = append([]byte(nil), tt.initial...)
			response = tt.response

			n, err := device.GetFeatureReport(report)
			if err != nil {
				t.Fatal(err)
			}

			if n != tt.wantN {
				t.Errorf("GetFeatureReport() = %d bytes, want %d", n, tt.wantN)
			}

			if !slices.Equal(report, tt.wantReport) {
				t.Errorf("report = %v, want %v", report, tt.wantReport)
			}

			if got.device != ioHIDDeviceRef(0x1234) {
				t.Errorf("device = %#x, want %#x", got.device, ioHIDDeviceRef(0x1234))
			}

			if got.reportType != kIOHIDReportTypeFeature {
				t.Errorf("report type = %d, want %d", got.reportType, kIOHIDReportTypeFeature)
			}

			if got.reportID != tt.wantID {
				t.Errorf("report ID = %d, want %d", got.reportID, tt.wantID)
			}

			if got.dataLength != int(tt.wantBufferLength) {
				t.Errorf("data length = %d, want %d", got.dataLength, tt.wantBufferLength)
			}

			if got.bufferLength != tt.wantBufferLength {
				t.Errorf("buffer length = %d, want %d", got.bufferLength, tt.wantBufferLength)
			}
		})
	}
}

func TestDeviceWriteWorker(t *testing.T) {
	original := ioHIDDeviceSetReport

	t.Cleanup(func() {
		ioHIDDeviceSetReport = original
	})

	type nativeCall struct {
		reportID cfIndex
		data     []byte
	}

	calls := make(chan nativeCall, 3)
	ioHIDDeviceSetReport = func(_ ioHIDDeviceRef, _ ioHIDReportType, reportID cfIndex, data []byte, _ cfIndex) ioReturn {
		calls <- nativeCall{reportID: reportID, data: data}
		return kIOReturnSuccess
	}

	device := newDarwinWriteTestDevice(t)
	for _, report := range [][]byte{
		{0, 1, 2, 3},
		{5, 4, 3, 2},
		{0, 6, 7, 8, 9},
	} {
		n, err := device.Write(context.Background(), report)
		if err != nil {
			t.Fatal(err)
		}

		if n != len(report) {
			t.Fatalf("Write() = %d bytes, want %d", n, len(report))
		}
	}

	first := <-calls
	if first.reportID != 0 || !slices.Equal(first.data, []byte{1, 2, 3, 0}) {
		t.Fatalf("first native call = id %d data %v", first.reportID, first.data)
	}

	second := <-calls
	if second.reportID != 5 || !slices.Equal(second.data, []byte{5, 4, 3, 2}) {
		t.Fatalf("second native call = id %d data %v", second.reportID, second.data)
	}

	third := <-calls
	if third.reportID != 0 || !slices.Equal(third.data, []byte{6, 7, 8, 9}) {
		t.Fatalf("third native call = id %d data %v", third.reportID, third.data)
	}
}

func TestDeviceWriteNativeFailure(t *testing.T) {
	original := ioHIDDeviceSetReport

	t.Cleanup(func() { ioHIDDeviceSetReport = original })

	ioHIDDeviceSetReport = func(ioHIDDeviceRef, ioHIDReportType, cfIndex, []byte, cfIndex) ioReturn {
		return kIOReturnNotPermitted
	}
	device := newDarwinWriteTestDevice(t)

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	n, err := device.Write(ctx, []byte{0, 1})
	if n != 0 || !errors.Is(err, os.ErrPermission) {
		t.Fatalf("Write() = %d, %v, want 0, os.ErrPermission", n, err)
	}
}

func TestDeviceWriteCancellationLeavesWorkerUsable(t *testing.T) {
	original := ioHIDDeviceSetReport

	t.Cleanup(func() {
		ioHIDDeviceSetReport = original
	})

	entered := make(chan struct{})
	nativeCtx, releaseNative := context.WithCancel(t.Context())
	observed := make(chan []byte, 1)

	var calls atomic.Int32

	ioHIDDeviceSetReport = func(_ ioHIDDeviceRef, _ ioHIDReportType, _ cfIndex, data []byte, _ cfIndex) ioReturn {
		if calls.Add(1) == 1 {
			close(entered)
			<-nativeCtx.Done()

			observed <- slices.Clone(data)
		}

		return kIOReturnSuccess
	}

	device := newDarwinWriteTestDevice(t)
	t.Cleanup(releaseNative)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	report := []byte{0, 1}
	result := make(chan error, 1)

	go func() {
		_, err := device.Write(ctx, report)
		result <- err
	}()

	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("native write did not start")
	}

	cancel()

	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Write() error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Write did not return after cancellation")
	}

	clear(report)
	releaseNative()

	select {
	case got := <-observed:
		if !slices.Equal(got, []byte{1, 0, 0, 0}) {
			t.Fatalf("in-flight native buffer = %v, want [1 0 0 0]", got)
		}
	case <-time.After(time.Second):
		t.Fatal("native write did not finish after release")
	}

	writeCtx, cancelWrite := context.WithTimeout(t.Context(), time.Second)
	defer cancelWrite()

	if _, err := device.Write(writeCtx, []byte{0, 2}); err != nil {
		t.Fatalf("second Write(): %v", err)
	}

	if got := calls.Load(); got != 2 {
		t.Fatalf("native calls = %d, want 2", got)
	}
}

func TestDeviceRemovalUnblocksReadAndWrite(t *testing.T) {
	original := ioHIDDeviceSetReport

	t.Cleanup(func() {
		ioHIDDeviceSetReport = original
	})

	writeStarted := make(chan struct{})
	releaseWrite := make(chan struct{})
	ioHIDDeviceSetReport = func(_ ioHIDDeviceRef, _ ioHIDReportType, _ cfIndex, _ []byte, _ cfIndex) ioReturn {
		close(writeStarted)
		<-releaseWrite

		return kIOReturnSuccess
	}

	device := newDarwinWriteTestDevice(t)
	device.reports = make(chan []byte)
	device.cbID = 0x1234
	registerDevice(device.cbID, device)
	t.Cleanup(func() {
		unregisterDevice(device.cbID)
	})

	readResult := make(chan error, 1)
	go func() {
		_, err := device.Read(context.Background(), make([]byte, 64))
		readResult <- err
	}()

	writeResult := make(chan error, 1)

	go func() {
		_, err := device.Write(context.Background(), []byte{0, 1})
		writeResult <- err
	}()

	<-writeStarted

	deviceRemovalCallback(device.cbID, kIOReturnSuccess, 0)

	if err := <-readResult; !errors.Is(err, errDarwinDeviceRemoved) {
		t.Fatalf("Read() error = %v, want %v", err, errDarwinDeviceRemoved)
	}

	if err := <-writeResult; !errors.Is(err, errDarwinDeviceRemoved) {
		t.Fatalf("Write() error = %v, want %v", err, errDarwinDeviceRemoved)
	}

	close(releaseWrite)
}

func TestDeviceReadPrefersRemovalAfterReportsClose(t *testing.T) {
	reports := make(chan []byte)
	close(reports)

	removed := make(chan struct{})
	close(removed)
	device := &Device{
		reports: reports,
		removed: removed,
	}

	for range 100 {
		if _, err := device.Read(context.Background(), make([]byte, 64)); !errors.Is(err, errDarwinDeviceRemoved) {
			t.Fatalf("Read() error = %v, want %v", err, errDarwinDeviceRemoved)
		}
	}
}

func newDarwinWriteTestDevice(t *testing.T) *Device {
	t.Helper()

	device := &Device{
		device:                 0x1234,
		outputReportByteLength: 4,
		closing:                make(chan struct{}),
		removed:                make(chan struct{}),
		writes:                 make(chan darwinWriteRequest),
		writeStopped:           make(chan struct{}),
	}
	go device.runWrites()

	t.Cleanup(func() {
		select {
		case <-device.closing:
		default:
			close(device.closing)
		}

		<-device.writeStopped
	})

	return device
}

func TestDeviceFeatureReportsRejectEmptyData(t *testing.T) {
	originalSet, originalGet := ioHIDDeviceSetReport, ioHIDDeviceGetReport

	t.Cleanup(func() {
		ioHIDDeviceSetReport, ioHIDDeviceGetReport = originalSet, originalGet
	})

	ioHIDDeviceSetReport = func(ioHIDDeviceRef, ioHIDReportType, cfIndex, []byte, cfIndex) ioReturn {
		t.Error("empty report reached IOHIDDeviceSetReport")

		return kIOReturnSuccess
	}
	ioHIDDeviceGetReport = func(ioHIDDeviceRef, ioHIDReportType, cfIndex, []byte, *cfIndex) ioReturn {
		t.Error("empty report reached IOHIDDeviceGetReport")

		return kIOReturnSuccess
	}

	device := &Device{device: 0x1234}
	tests := []struct {
		name   string
		report []byte
	}{
		{
			name:   "nil report",
			report: nil,
		},
		{
			name:   "empty report",
			report: []byte{},
		},
		{
			name:   "unnumbered report without data",
			report: []byte{0},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := device.SendFeatureReport(tt.report)
			if err, target := err, ErrEmptyFeatureReport; !errors.Is(err, target) {
				t.Errorf("got error %v, want errors.Is(error, %#v)", err, target)
			}

			n, err := device.GetFeatureReport(tt.report)
			if err, target := err, ErrEmptyFeatureReport; !errors.Is(err, target) {
				t.Errorf("got error %v, want errors.Is(error, %#v)", err, target)
			}

			if got, want := n, 0; got != want {
				t.Errorf("got %d bytes, want %d", got, want)
			}
		})
	}
}

func TestDeviceWriteRejectsOversizedReport(t *testing.T) {
	original := ioHIDDeviceSetReport

	t.Cleanup(func() {
		ioHIDDeviceSetReport = original
	})

	ioHIDDeviceSetReport = func(ioHIDDeviceRef, ioHIDReportType, cfIndex, []byte, cfIndex) ioReturn {
		t.Error("oversized report reached IOHIDDeviceSetReport")

		return kIOReturnSuccess
	}

	device := newDarwinWriteTestDevice(t)
	tests := []struct {
		name   string
		report []byte
	}{
		{
			name:   "unnumbered report",
			report: []byte{0, 1, 2, 3, 4, 5},
		},
		{
			name:   "numbered report",
			report: []byte{5, 1, 2, 3, 4},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, err := device.Write(t.Context(), tt.report)
			if err, target := err, ErrReportTooLarge; !errors.Is(err, target) {
				t.Fatalf("got error %v, want errors.Is(error, %#v)", err, target)
			}

			if got, want := n, 0; got != want {
				t.Errorf("got %d bytes, want %d", got, want)
			}
		})
	}
}

func TestDeviceWriteSendsReportAsGivenWhenLengthUnknown(t *testing.T) {
	original := ioHIDDeviceSetReport

	t.Cleanup(func() {
		ioHIDDeviceSetReport = original
	})

	calls := make(chan []byte, 2)
	ioHIDDeviceSetReport = func(_ ioHIDDeviceRef, _ ioHIDReportType, _ cfIndex, data []byte, _ cfIndex) ioReturn {
		calls <- data

		return kIOReturnSuccess
	}

	device := newDarwinWriteTestDevice(t)
	device.outputReportByteLength = 0

	tests := []struct {
		name   string
		report []byte
		want   []byte
	}{
		{
			name:   "unnumbered report",
			report: []byte{0, 1, 2},
			want:   []byte{1, 2},
		},
		{
			name:   "numbered report",
			report: []byte{5, 1, 2, 3, 4, 5},
			want:   []byte{5, 1, 2, 3, 4, 5},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n, err := device.Write(t.Context(), tt.report)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got, want := n, len(tt.report); got != want {
				t.Errorf("got %d bytes, want %d", got, want)
			}

			if got, want := <-calls, tt.want; !slices.Equal(got, want) {
				t.Errorf("got native report %v, want %v", got, want)
			}
		})
	}
}
