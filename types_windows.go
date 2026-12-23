package hid

import (
	"sync"

	"golang.org/x/sys/windows"
)

type Device struct {
	hFile                   windows.Handle
	inputReportByteLength   uint16
	outputReportByteLength  uint16
	featureReportByteLength uint16
	readTimeout             uint32
	readMu                  sync.Mutex
	writeMu                 sync.Mutex
	ioMu                    sync.Mutex // serializes request submission with Close
	closed                  bool
	handleMu                sync.RWMutex // serializes context cancellation with handle closure
	handleClosed            bool
	closeOnce               sync.Once
	closeErr                error
}

type ioResult struct {
	n    int
	data []byte
	err  error
}
