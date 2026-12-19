package hid

import "errors"

var (
	ErrEmptyFeatureReport = errors.New("hid: empty feature report")
	ErrNoFeatureReports   = errors.New("hid: device has no feature reports")
	ErrReportTooLarge     = errors.New("hid: report exceeds the device report length")
)
