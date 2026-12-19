package hid

import (
	"runtime"
	"sync"
)

const (
	kCFStringEncodingUTF8                = 0x08000100
	kCFNumberSInt32Type                  = 3
	kCFAllocatorDefault   cfAllocatorRef = 0x0

	kIOHIDManagerOptionNone ioOptionBits    = 0x0
	kIOHIDReportTypeInput   ioHIDReportType = 0
	kIOHIDReportTypeOutput  ioHIDReportType = 1
	kIOHIDReportTypeFeature ioHIDReportType = 2

	kIOReturnSuccess       ioReturn = 0
	kIOReturnNotPrivileged ioReturn = -536870207 // 0xe00002c1
	kIOReturnNotPermitted  ioReturn = -536870174 // 0xe00002e2
	kCFRunLoopRunFinished           = 1

	kCFRunLoopDefaultMode = "kCFRunLoopDefaultMode"
)

type (
	cfAllocatorRef  uintptr
	cfDictionaryRef uintptr
	cfNumberRef     uintptr
	cfTypeRef       uintptr
	cfStringRef     uintptr
	cfSetRef        uintptr
	ioHIDManagerRef uintptr
	ioHIDDeviceRef  uintptr
	ioServiceRef    uintptr
	cfIndex         int64
	ioReturn        int32
	ioOptionBits    uint32
	ioHIDReportType int32
)

type Device struct {
	device                 ioHIDDeviceRef
	inputReportByteLength  int
	outputReportByteLength int
	// outputReportLengthAssumed marks the fallback used when IOKit reports no
	// output report size; a guessed length is never enforced.
	outputReportLengthAssumed bool
	inputReportBuffer         []byte
	inputReportBufferPin      runtime.Pinner

	reports      chan []byte
	ready        chan struct{}
	stopped      chan struct{}
	closing      chan struct{}
	removed      chan struct{}
	writes       chan darwinWriteRequest
	writeStopped chan struct{}

	runLoop    uintptr
	cbID       uintptr
	closeMu    sync.Mutex
	removeOnce sync.Once
	closed     bool
}
