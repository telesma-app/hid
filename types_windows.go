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
	featureMu               sync.Mutex   // serializes feature report requests
	mu                      sync.RWMutex // guards closed, and the handle against Close
	closed                  bool
	closeOnce               sync.Once
	closeErr                error
}

type ioResult struct {
	n    int
	data []byte
	err  error
}
