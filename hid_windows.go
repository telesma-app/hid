//go:generate powershell -Command "go tool cgo -godefs types_hid_windows.go | Set-Content -Path ztypes_hid_windows.go -Encoding UTF8"
package hid

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modHidsdi                            = windows.NewLazySystemDLL("hid.dll")
	procHidD_GetHidGuid                  = modHidsdi.NewProc("HidD_GetHidGuid")
	procHidD_GetAttributes               = modHidsdi.NewProc("HidD_GetAttributes")
	procHidD_GetManufacturerString       = modHidsdi.NewProc("HidD_GetManufacturerString")
	procHidD_GetProductString            = modHidsdi.NewProc("HidD_GetProductString")
	procHidD_GetSerialNumberString       = modHidsdi.NewProc("HidD_GetSerialNumberString")
	procHidD_GetPreparsedData            = modHidsdi.NewProc("HidD_GetPreparsedData")
	procHidD_FreePreparsedData           = modHidsdi.NewProc("HidD_FreePreparsedData")
	procHidP_GetCaps                     = modHidsdi.NewProc("HidP_GetCaps")
	modSetupapi                          = windows.NewLazySystemDLL("setupapi.dll")
	procSetupDiGetClassDevsW             = modSetupapi.NewProc("SetupDiGetClassDevsW")
	procSetupDiDestroyDeviceInfoList     = modSetupapi.NewProc("SetupDiDestroyDeviceInfoList")
	procSetupDiEnumDeviceInterfaces      = modSetupapi.NewProc("SetupDiEnumDeviceInterfaces")
	procSetupDiGetDeviceInstanceIdW      = modSetupapi.NewProc("SetupDiGetDeviceInstanceIdW")
	procSetupDiGetDeviceInterfaceDetailW = modSetupapi.NewProc("SetupDiGetDeviceInterfaceDetailW")
	procSetupDiGetDevicePropertyW        = modSetupapi.NewProc("SetupDiGetDevicePropertyW")
	procSetupDiOpenDeviceInfoW           = modSetupapi.NewProc("SetupDiOpenDeviceInfoW")
)

var (
	windowsReadFile            = windows.ReadFile
	windowsWriteFile           = windows.WriteFile
	windowsDeviceIoControl     = windows.DeviceIoControl
	windowsCancelIoEx          = windows.CancelIoEx
	windowsCloseHandle         = windows.Close
	windowsGetOverlappedResult = windows.GetOverlappedResult
	windowsGetAttributes       = getAttributes
	windowsGetString           = getHIDString
	windowsGetPreparsedData    = getPreparsedData
	windowsFreePreparsedData   = freePreparsedData
	windowsGetCaps             = getCaps
)

func setupDiDestroyDeviceInfoList(deviceInfoSet windows.Handle) error {
	r1, _, err := procSetupDiDestroyDeviceInfoList.Call(uintptr(deviceInfoSet))
	if r1 == 0 {
		return err
	}

	return nil
}

func getHidGuid() (*windows.GUID, error) {
	var hidGuid windows.GUID

	_, _, err := procHidD_GetHidGuid.Call(
		uintptr(unsafe.Pointer(&hidGuid)),
	)
	if !errors.Is(err, windows.NOERROR) {
		return nil, err
	}

	return &hidGuid, nil
}

func getAttributes(hidDeviceObject windows.Handle) (*_HIDD_ATTRIBUTES, error) {
	var hidAttributes _HIDD_ATTRIBUTES

	hidAttributes.Size = uint32(unsafe.Sizeof(hidAttributes))

	r1, _, err := procHidD_GetAttributes.Call(
		uintptr(hidDeviceObject),
		uintptr(unsafe.Pointer(&hidAttributes)),
	)
	if r1 == 0 {
		return nil, err
	}

	return &hidAttributes, nil
}

func getHIDString(hidDeviceObject windows.Handle, proc *windows.LazyProc) (string, error) {
	var buf [126]uint16

	r1, _, err := proc.Call(
		uintptr(hidDeviceObject),
		uintptr(unsafe.Pointer(&buf[0])),
		unsafe.Sizeof(buf),
	)
	if r1 == 0 {
		return "", err
	}

	return windows.UTF16ToString(buf[:]), nil
}

func getPreparsedData(hidDeviceObject windows.Handle) (_PHIDP_PREPARSED_DATA, error) {
	var preparsedData _PHIDP_PREPARSED_DATA

	r1, _, err := procHidD_GetPreparsedData.Call(
		uintptr(hidDeviceObject),
		uintptr(unsafe.Pointer(&preparsedData)),
	)
	if r1 == 0 {
		return 0, err
	}

	return preparsedData, nil
}

func freePreparsedData(preparsedData _PHIDP_PREPARSED_DATA) error {
	r1, _, err := procHidD_FreePreparsedData.Call(
		uintptr(preparsedData),
	)
	if r1 == 0 {
		return err
	}

	return nil
}

func getCaps(preparsedData _PHIDP_PREPARSED_DATA) (*_HIDP_CAPS, error) {
	var caps _HIDP_CAPS

	r1, _, err := procHidP_GetCaps.Call(
		uintptr(preparsedData),
		uintptr(unsafe.Pointer(&caps)),
	)
	if r1 != _HIDP_STATUS_SUCCESS {
		return nil, err
	}

	return &caps, nil
}

func setupDiGetClassDevs(
	guid *windows.GUID,
	enumerator string,
	hwndParent windows.Handle,
	flags windows.DIGCF,
) (windows.Handle, error) {
	var enumeratorW *uint16 = nil
	if enumerator != "" {
		enumeratorW = windows.StringToUTF16Ptr(enumerator)
	}

	r1, _, err := procSetupDiGetClassDevsW.Call(
		uintptr(unsafe.Pointer(guid)),
		uintptr(unsafe.Pointer(enumeratorW)),
		uintptr(hwndParent),
		uintptr(flags),
	)
	if !errors.Is(err, windows.NOERROR) {
		return 0, err
	}

	return windows.Handle(r1), nil
}

func setupDiEnumDeviceInterfaces(
	deviceInfoSet windows.Handle,
	devInfoData *_SP_DEVINFO_DATA,
	interfaceClassGuid *windows.GUID,
	memberIndex uint32,
) (*_SP_DEVICE_INTERFACE_DATA, error) {
	var deviceInterfaceData _SP_DEVICE_INTERFACE_DATA

	deviceInterfaceData.CbSize = uint32(unsafe.Sizeof(deviceInterfaceData))

	r1, _, err := procSetupDiEnumDeviceInterfaces.Call(
		uintptr(deviceInfoSet),
		uintptr(unsafe.Pointer(devInfoData)),
		uintptr(unsafe.Pointer(interfaceClassGuid)),
		uintptr(memberIndex),
		uintptr(unsafe.Pointer(&deviceInterfaceData)),
	)
	if r1 == 0 {
		return nil, err
	}

	return &deviceInterfaceData, nil
}

func setupDiGetDeviceInstanceIdW(
	deviceSetInfo windows.Handle,
	devInfoData *_SP_DEVINFO_DATA,
) (string, error) {
	var requiredSize uint32

	r1, _, err := procSetupDiGetDeviceInstanceIdW.Call(
		uintptr(deviceSetInfo),
		uintptr(unsafe.Pointer(devInfoData)),
		0,
		0,
		uintptr(unsafe.Pointer(&requiredSize)),
	)
	if r1 == 0 && !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		return "", err
	}

	friendlyNameBuf := make([]uint16, requiredSize)

	r1, _, err = procSetupDiGetDeviceInstanceIdW.Call(
		uintptr(deviceSetInfo),
		uintptr(unsafe.Pointer(devInfoData)),
		uintptr(unsafe.Pointer(&friendlyNameBuf[0])),
		uintptr(requiredSize),
		uintptr(unsafe.Pointer(&requiredSize)),
	)
	if r1 == 0 {
		return "", err
	}

	return windows.UTF16ToString(friendlyNameBuf), nil
}

func setupDiGetDeviceInterfaceDetailW(
	deviceInfoSet windows.Handle,
	deviceInterfaceData *_SP_DEVICE_INTERFACE_DATA,
) (
	deviceInterfaceDetailData *_SP_DEVICE_INTERFACE_DETAIL_DATA_W,
	deviceInfoData *_SP_DEVINFO_DATA,
	err error,
) {
	var requiredSize uint32

	r1, _, err := procSetupDiGetDeviceInterfaceDetailW.Call(
		uintptr(deviceInfoSet),
		uintptr(unsafe.Pointer(deviceInterfaceData)),
		0,
		0,
		uintptr(unsafe.Pointer(&requiredSize)),
		uintptr(unsafe.Pointer(deviceInfoData)),
	)
	if r1 == 0 && !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		return nil, nil, err
	}

	detailDataBuf := make([]byte, requiredSize)
	deviceInterfaceDetailData = (*_SP_DEVICE_INTERFACE_DETAIL_DATA_W)(unsafe.Pointer(&detailDataBuf[0]))
	deviceInterfaceDetailData.CbSize = uint32(unsafe.Sizeof(*deviceInterfaceDetailData))
	deviceInfoData = new(_SP_DEVINFO_DATA)
	deviceInfoData.CbSize = uint32(unsafe.Sizeof(*deviceInfoData))

	r1, _, err = procSetupDiGetDeviceInterfaceDetailW.Call(
		uintptr(deviceInfoSet),
		uintptr(unsafe.Pointer(deviceInterfaceData)),
		uintptr(unsafe.Pointer(deviceInterfaceDetailData)),
		uintptr(requiredSize),
		uintptr(unsafe.Pointer(&requiredSize)),
		uintptr(unsafe.Pointer(deviceInfoData)),
	)
	if r1 == 0 {
		return nil, nil, err
	}

	return deviceInterfaceDetailData, deviceInfoData, nil
}

func setupDiGetDevicePropertyW(
	deviceInfoSet windows.Handle,
	deviceInfoData *_SP_DEVINFO_DATA,
	devPropKey *windows.DEVPROPKEY,
) (
	devPropType windows.DEVPROPTYPE,
	propertyBuffer []byte,
	err error,
) {
	var requiredSize uint32

	r1, _, err := procSetupDiGetDevicePropertyW.Call(
		uintptr(deviceInfoSet),
		uintptr(unsafe.Pointer(deviceInfoData)),
		uintptr(unsafe.Pointer(devPropKey)),
		uintptr(unsafe.Pointer(&devPropType)),
		0,
		0,
		uintptr(unsafe.Pointer(&requiredSize)),
		0,
	)
	if r1 == 0 && !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		return 0, nil, err
	}

	if requiredSize == 0 {
		return 0, nil, errors.New("invalid RequiredSize was returned")
	}

	propertyBuffer = make([]byte, requiredSize)

	r1, _, err = procSetupDiGetDevicePropertyW.Call(
		uintptr(deviceInfoSet),
		uintptr(unsafe.Pointer(deviceInfoData)),
		uintptr(unsafe.Pointer(devPropKey)),
		uintptr(unsafe.Pointer(&devPropType)),
		uintptr(unsafe.Pointer(&propertyBuffer[0])),
		uintptr(requiredSize),
		uintptr(unsafe.Pointer(&requiredSize)),
		0,
	)
	if r1 == 0 {
		return 0, nil, err
	}

	return devPropType, propertyBuffer, nil
}

// setupDiOpenDeviceInfoW adds a device to the set by its instance ID.
func setupDiOpenDeviceInfoW(deviceInfoSet windows.Handle, instanceID string) (*_SP_DEVINFO_DATA, error) {
	instanceIDW, err := windows.UTF16PtrFromString(instanceID)
	if err != nil {
		return nil, err
	}

	var deviceInfoData _SP_DEVINFO_DATA

	deviceInfoData.CbSize = uint32(unsafe.Sizeof(deviceInfoData))

	r1, _, err := procSetupDiOpenDeviceInfoW.Call(
		uintptr(deviceInfoSet),
		uintptr(unsafe.Pointer(instanceIDW)),
		0,
		0,
		uintptr(unsafe.Pointer(&deviceInfoData)),
	)
	if r1 == 0 {
		return nil, err
	}

	return &deviceInfoData, nil
}

// setupDiGetDeviceStringW also returns the first string of a string list.
func setupDiGetDeviceStringW(
	deviceInfoSet windows.Handle,
	deviceInfoData *_SP_DEVINFO_DATA,
	devPropKey *windows.DEVPROPKEY,
) (string, error) {
	propertyType, buf, err := setupDiGetDevicePropertyW(deviceInfoSet, deviceInfoData, devPropKey)
	if err != nil {
		return "", err
	}

	if propertyType != windows.DEVPROP_TYPE_STRING && propertyType != windows.DEVPROP_TYPE_STRING_LIST {
		return "", errors.New("string was expected")
	}

	return windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&buf[0])), len(buf)/2)), nil
}

// A composite device has a node per interface (MI_nn) below the USB device.
func parseWindowsUSBParent(id string) (usb, composite bool, interfaceNbr int) {
	id = strings.ToUpper(id)
	if !strings.HasPrefix(id, `USB\`) {
		return false, false, -1
	}

	_, rest, found := strings.Cut(id, "&MI_")
	if !found {
		return true, false, 0
	}

	if len(rest) < 2 {
		return true, true, -1
	}

	n, err := strconv.ParseUint(rest[:2], 16, 8)
	if err != nil {
		return true, true, -1
	}

	return true, true, int(n)
}

func windowsUSBLocation(deviceInfoSet windows.Handle, usbID string, composite bool) Descriptor[string] {
	usbDevice, err := setupDiOpenDeviceInfoW(deviceInfoSet, usbID)
	if err == nil && composite {
		if usbID, err = setupDiGetDeviceStringW(deviceInfoSet, usbDevice, &devpkeyDeviceParent); err == nil {
			usbDevice, err = setupDiOpenDeviceInfoW(deviceInfoSet, usbID)
		}
	}

	var location string
	if err == nil {
		location, err = setupDiGetDeviceStringW(deviceInfoSet, usbDevice, &devpkeyDeviceLocationPaths)
	}

	if err != nil {
		return Descriptor[string]{Err: fmt.Errorf("USB location: %w", err)}
	}

	return Descriptor[string]{Value: &location}
}

func getDeviceInfo(devPath string) (*DeviceInfo, error) {
	deviceInfo := &DeviceInfo{Path: devPath}
	devicePathPtr := windows.StringToUTF16Ptr(devPath)

	hFile, err := windows.CreateFile(
		devicePathPtr,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		return deviceInfo, err
	}
	defer func() {
		_ = windows.Close(hFile)
	}()

	return deviceInfo, fillWindowsDeviceInfo(deviceInfo, hFile)
}

func fillWindowsDeviceInfo(deviceInfo *DeviceInfo, hFile windows.Handle) error {
	attrs, err := windowsGetAttributes(hFile)
	if err != nil {
		deviceInfo.VendorID = Descriptor[uint16]{Err: err}
		deviceInfo.ProductID = Descriptor[uint16]{Err: err}
	} else {
		deviceInfo.VendorID = Descriptor[uint16]{Value: new(attrs.VendorID)}
		deviceInfo.ProductID = Descriptor[uint16]{Value: new(attrs.ProductID)}
		deviceInfo.ReleaseNbr = attrs.VersionNumber
	}

	deviceInfo.MfrStr = readWindowsString(hFile, procHidD_GetManufacturerString)
	deviceInfo.ProductStr = readWindowsString(hFile, procHidD_GetProductString)
	deviceInfo.SerialNbr = readWindowsString(hFile, procHidD_GetSerialNumberString)

	preparsedData, err := windowsGetPreparsedData(hFile)
	if err != nil {
		return err
	}
	defer func() {
		_ = windowsFreePreparsedData(preparsedData)
	}()

	caps, err := windowsGetCaps(preparsedData)
	if err != nil {
		return err
	}

	deviceInfo.UsagePage = caps.UsagePage
	deviceInfo.Usage = caps.Usage

	return nil
}

func readWindowsString(handle windows.Handle, proc *windows.LazyProc) Descriptor[string] {
	value, err := windowsGetString(handle, proc)
	if err != nil {
		return Descriptor[string]{Err: err}
	}

	return Descriptor[string]{Value: new(value)}
}

var (
	devpkeyDeviceDevNodeStatus = windows.DEVPROPKEY{
		FmtID: windows.DEVPROPGUID(windows.GUID{
			Data1: 0x4340a6c5,
			Data2: 0x93fa,
			Data3: 0x4706,
			Data4: [8]byte{0x97, 0x2c, 0x7b, 0x64, 0x80, 0x08, 0xa5, 0xa7},
		}),
		PID: 2,
	}
	devpkeyDeviceParent = windows.DEVPROPKEY{
		FmtID: windows.DEVPROPGUID(windows.GUID{
			Data1: 0x4340a6c5,
			Data2: 0x93fa,
			Data3: 0x4706,
			Data4: [8]byte{0x97, 0x2c, 0x7b, 0x64, 0x80, 0x08, 0xa5, 0xa7},
		}),
		PID: 8,
	}
	devpkeyDeviceLocationPaths = windows.DEVPROPKEY{
		FmtID: windows.DEVPROPGUID(windows.GUID{
			Data1: 0xa45c254e,
			Data2: 0xdf1c,
			Data3: 0x4efd,
			Data4: [8]byte{0x80, 0x20, 0x67, 0xd1, 0x46, 0xa8, 0x50, 0xe0},
		}),
		PID: 37,
	}
)

func Enumerate(options ...EnumerateOption) iter.Seq2[*DeviceInfo, error] {
	opts := newEnumerateOptions(options)

	return func(yield func(deviceInfo *DeviceInfo, err error) bool) {
		guid, err := getHidGuid()
		if err != nil {
			yield(nil, err)
			return
		}

		deviceInfoSet, err := setupDiGetClassDevs(
			guid,
			"",
			0,
			windows.DIGCF_PRESENT|windows.DIGCF_DEVICEINTERFACE,
		)
		if err != nil {
			yield(nil, err)
			return
		}
		defer func() {
			_ = setupDiDestroyDeviceInfoList(deviceInfoSet)
		}()

		for interfaceMemberIndex := uint32(0); ; interfaceMemberIndex++ {
			deviceInterfaceData, err := setupDiEnumDeviceInterfaces(
				deviceInfoSet,
				nil,
				guid,
				interfaceMemberIndex,
			)
			if err != nil {
				if errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
					return
				}

				yield(nil, err)

				return
			}

			deviceInterfaceDetailData, deviceInfoData, err := setupDiGetDeviceInterfaceDetailW(
				deviceInfoSet,
				deviceInterfaceData,
			)
			if err != nil {
				yield(nil, err)
				return
			}

			propertyType, statusBuf, metadataErr := setupDiGetDevicePropertyW(deviceInfoSet, deviceInfoData, &devpkeyDeviceDevNodeStatus)
			if metadataErr == nil {
				if propertyType != windows.DEVPROP_TYPE_UINT32 {
					metadataErr = errors.New("device node status: uint32 was expected")
				} else {
					status := *(*uint32)(unsafe.Pointer(&statusBuf[0]))
					if (status&_DN_HAS_PROBLEM) == _DN_HAS_PROBLEM ||
						(status&_DN_STARTED) != _DN_STARTED ||
						(status&_DN_DRIVER_LOADED) != _DN_DRIVER_LOADED {
						continue
					}
				}
			}

			devicePath := windows.UTF16PtrToString(&deviceInterfaceDetailData.DevicePath[0])
			deviceInfo, err := getDeviceInfo(devicePath)
			metadataErr = errors.Join(metadataErr, err)
			deviceInfo.InterfaceNbr = -1

			instanceID, err := setupDiGetDeviceInstanceIdW(deviceInfoSet, deviceInfoData)
			metadataErr = errors.Join(metadataErr, err)
			deviceInfo.InstanceID = instanceID

			parentID, err := setupDiGetDeviceStringW(deviceInfoSet, deviceInfoData, &devpkeyDeviceParent)
			if err != nil {
				metadataErr = errors.Join(metadataErr, fmt.Errorf("parent device: %w", err))
			} else {
				deviceInfo.ParentDeviceID = parentID

				usb, composite, interfaceNbr := parseWindowsUSBParent(parentID)
				if usb {
					deviceInfo.InterfaceNbr = interfaceNbr
					deviceInfo.USBLocation = windowsUSBLocation(deviceInfoSet, parentID, composite)
				}
			}

			if !opts.match(deviceInfo) {
				if metadataErr != nil && !opts.excludes(deviceInfo) && !yield(nil, metadataErr) {
					return
				}

				continue
			}

			if !yield(deviceInfo, metadataErr) {
				return
			}
		}
	}
}

type Option func(*Device)

func WithReadTimeout(timeout time.Duration) Option {
	return func(device *Device) {
		device.readTimeout = uint32(timeout.Milliseconds())
	}
}

func OpenPath(path string, opts ...Option) (*Device, error) {
	d := &Device{
		readTimeout: windows.INFINITE,
	}
	for _, opt := range opts {
		opt(d)
	}

	devicePathPtr := windows.StringToUTF16Ptr(path)

	hFile, err := windows.CreateFile(
		devicePathPtr,
		windows.GENERIC_WRITE|windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		return nil, err
	}

	closeOnError := true
	defer func() {
		if closeOnError {
			_ = windows.Close(hFile)
		}
	}()

	preparsedData, err := getPreparsedData(hFile)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = freePreparsedData(preparsedData)
	}()

	caps, err := getCaps(preparsedData)
	if err != nil {
		return nil, err
	}

	d.inputReportByteLength = caps.InputReportByteLength
	d.outputReportByteLength = caps.OutputReportByteLength
	d.featureReportByteLength = caps.FeatureReportByteLength
	d.hFile = hFile
	closeOnError = false

	return d, nil
}

func (d *Device) Read(ctx context.Context, p []byte) (n int, err error) {
	r := d.runIO(ctx, &d.readMu, d.read)
	if r.err != nil {
		return 0, r.err
	}

	return copy(p, r.data), nil
}

func (d *Device) Write(ctx context.Context, p []byte) (n int, err error) {
	if len(p) > int(d.outputReportByteLength) {
		return 0, ErrReportTooLarge
	}

	buf := make([]byte, d.outputReportByteLength)
	copy(buf, p)

	r := d.runIO(ctx, &d.writeMu, func(ctx context.Context, overlapped *windows.Overlapped) ioResult {
		return d.write(ctx, buf, overlapped)
	})
	if r.err != nil {
		return 0, r.err
	}

	// The native write is padded, so report the caller's byte count.
	return len(p), nil
}

// runIO runs op on its own goroutine so that a cancelled ctx returns at once.
// mu stays locked until op has finished with the handle.
func (d *Device) runIO(
	ctx context.Context,
	mu *sync.Mutex,
	op func(context.Context, *windows.Overlapped) ioResult,
) ioResult {
	mu.Lock()

	if err := ctx.Err(); err != nil {
		mu.Unlock()
		return ioResult{err: err}
	}

	hEvent, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		mu.Unlock()
		return ioResult{err: err}
	}

	overlapped := &windows.Overlapped{HEvent: hEvent}
	result := make(chan ioResult, 1)

	go func() {
		defer mu.Unlock()
		defer func() { _ = windows.Close(hEvent) }()

		result <- op(ctx, overlapped)
	}()

	select {
	case <-ctx.Done():
		d.cancel(overlapped)
		return ioResult{err: ctx.Err()}
	case r := <-result:
		return r
	}
}

// submit starts an overlapped request unless the device is closed.
func (d *Device) submit(
	ctx context.Context,
	start func(windows.Handle, []byte, *uint32, *windows.Overlapped) error,
	buf []byte,
	overlapped *windows.Overlapped,
) error {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.closed {
		return ErrDeviceClosed
	}

	var done uint32
	if err := start(d.hFile, buf, &done, overlapped); err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		return err
	}

	// A cancellation that came before the request existed found nothing to cancel.
	if ctx.Err() != nil {
		_ = windowsCancelIoEx(d.hFile, overlapped)
	}

	return nil
}

// await waits for a submitted request and returns the transferred byte count.
func (d *Device) await(ctx context.Context, overlapped *windows.Overlapped) (uint32, error) {
	var done uint32

	err := windowsGetOverlappedResult(d.hFile, overlapped, &done, true)
	if !errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
		return done, err
	}

	// Name what aborted the request.
	d.mu.RLock()
	closed := d.closed
	d.mu.RUnlock()

	if closed {
		return 0, ErrDeviceClosed
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return 0, ctxErr
	}

	return 0, err
}

// cancel aborts one request. Close aborts the rest itself, and the handle
// may be gone after it.
func (d *Device) cancel(overlapped *windows.Overlapped) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if !d.closed {
		_ = windowsCancelIoEx(d.hFile, overlapped)
	}
}

func (d *Device) read(ctx context.Context, overlapped *windows.Overlapped) ioResult {
	buf := make([]byte, d.inputReportByteLength)
	defer runtime.KeepAlive(buf)

	if err := d.submit(ctx, windowsReadFile, buf, overlapped); err != nil {
		return ioResult{err: err}
	}

	event, err := windows.WaitForSingleObject(overlapped.HEvent, d.readTimeout)
	if err == nil && event != windows.WAIT_OBJECT_0 {
		err = fmt.Errorf("unexpected event: %d", event)
	}

	if err != nil {
		_ = windowsCancelIoEx(d.hFile, overlapped)
		_, _ = d.await(ctx, overlapped)

		return ioResult{err: err}
	}

	done, err := d.await(ctx, overlapped)
	if err != nil {
		return ioResult{err: err}
	}

	if done == 0 {
		return ioResult{err: errors.New("no data received")}
	}

	// InputReportByteLength is the maximum size, not the number of bytes read.
	buf = buf[:done]

	// Remove report ID
	if buf[0] == 0 {
		buf = buf[1:]
	}

	return ioResult{n: len(buf), data: buf}
}

func (d *Device) write(ctx context.Context, buf []byte, overlapped *windows.Overlapped) ioResult {
	defer runtime.KeepAlive(buf)

	if err := d.submit(ctx, windowsWriteFile, buf, overlapped); err != nil {
		return ioResult{err: err}
	}

	done, err := d.await(ctx, overlapped)
	if err != nil {
		return ioResult{err: err}
	}

	if done != uint32(len(buf)) {
		return ioResult{err: fmt.Errorf("expected %d bytes, got %d", len(buf), done)}
	}

	return ioResult{n: len(buf)}
}

func (d *Device) SendFeatureReport(report []byte) error {
	if d.featureReportByteLength == 0 {
		return ErrNoFeatureReports
	}

	if len(report) > int(d.featureReportByteLength) {
		return ErrReportTooLarge
	}

	buffer := make([]byte, d.featureReportByteLength)
	copy(buffer, report)

	return d.runIO(context.Background(), &d.featureMu, func(ctx context.Context, overlapped *windows.Overlapped) ioResult {
		return d.setFeature(ctx, buffer, overlapped)
	}).err
}

// setFeature sends the request that HidD_SetFeature would, in a form that
// Close can cancel and wait for.
func (d *Device) setFeature(ctx context.Context, buf []byte, overlapped *windows.Overlapped) ioResult {
	defer runtime.KeepAlive(buf)

	if err := d.submit(ctx, ioctlSetFeature, buf, overlapped); err != nil {
		return ioResult{err: err}
	}

	_, err := d.await(ctx, overlapped)

	return ioResult{err: err}
}

func ioctlSetFeature(h windows.Handle, buf []byte, done *uint32, overlapped *windows.Overlapped) error {
	return windowsDeviceIoControl(h, _IOCTL_HID_SET_FEATURE, unsafe.SliceData(buf), uint32(len(buf)), nil, 0, done, overlapped)
}

// GetFeatureReport returns the number of bytes the device sent, including the
// report ID.
func (d *Device) GetFeatureReport(report []byte) (int, error) {
	if len(report) == 0 {
		return 0, ErrEmptyFeatureReport
	}

	if d.featureReportByteLength == 0 {
		return 0, ErrNoFeatureReports
	}

	buffer := make([]byte, d.featureReportByteLength)
	buffer[0] = report[0]

	r := d.runIO(context.Background(), &d.featureMu, func(ctx context.Context, overlapped *windows.Overlapped) ioResult {
		return d.getFeature(ctx, buffer, overlapped)
	})
	if r.err != nil {
		return 0, r.err
	}

	return copy(report, r.data), nil
}

// getFeature sends the request itself because HidD_GetFeature does not report
// the length of the reply.
func (d *Device) getFeature(ctx context.Context, buf []byte, overlapped *windows.Overlapped) ioResult {
	defer runtime.KeepAlive(buf)

	// The reply may start with a different ID.
	unnumbered := buf[0] == 0

	if err := d.submit(ctx, ioctlGetFeature, buf, overlapped); err != nil {
		return ioResult{err: err}
	}

	done, err := d.await(ctx, overlapped)
	if err != nil {
		return ioResult{err: err}
	}

	n := int(done)
	if unnumbered {
		// The count leaves out the zero that stands for the missing ID.
		n++
	}

	n = min(n, len(buf))

	return ioResult{n: n, data: buf[:n]}
}

func ioctlGetFeature(h windows.Handle, buf []byte, done *uint32, overlapped *windows.Overlapped) error {
	return windowsDeviceIoControl(h, _IOCTL_HID_GET_FEATURE, nil, 0, unsafe.SliceData(buf), uint32(len(buf)), done, overlapped)
}

// Close cancels pending reads, writes and feature report requests and waits
// for them to finish. Later ones return ErrDeviceClosed.
func (d *Device) Close() error {
	d.closeOnce.Do(func() {
		// No request starts after this, and those in flight are cancelled.
		d.mu.Lock()
		d.closed = true
		cancelErr := windowsCancelIoEx(d.hFile, nil)
		d.mu.Unlock()

		// A cancelled request uses the handle until it completes.
		d.readMu.Lock()
		defer d.readMu.Unlock()

		d.writeMu.Lock()
		defer d.writeMu.Unlock()

		d.featureMu.Lock()
		defer d.featureMu.Unlock()

		d.closeErr = windowsCloseHandle(d.hFile)
		if cancelErr != nil && !errors.Is(cancelErr, windows.ERROR_NOT_FOUND) {
			d.closeErr = cancelErr
		}
	})

	return d.closeErr
}
