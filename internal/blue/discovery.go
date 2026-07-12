package blue

import (
	"strings"

	"tinygo.org/x/bluetooth"
)

// UuidDeskAdvService is the GATT service UUID advertised by IDÅSEN-class
// Linak BLE desk controllers (see also desk.UuidAdvSvc).
var UuidDeskAdvService = MustParseUUID("99fa0001-338a-1024-8a49-009c0215f78a")

// Discovery is a heap-safe snapshot of scan data. It may be used after the
// BLE scan callback returns (unlike *bluetooth.ScanResult pointers taken from
// that callback).
type Discovery struct {
	Address        bluetooth.Address
	RSSI           int16
	LocalName      string
	HasDeskService bool
}

type addrState struct {
	sentOnce     bool
	lastSentName string
	lastSentDesk bool
	bestName     string
	bestDesk     bool
}

func (s *addrState) snapshotFrom(result bluetooth.ScanResult) {
	if name := strings.TrimSpace(result.LocalName()); name != "" {
		s.bestName = name
	}
	if result.HasServiceUUID(UuidDeskAdvService) {
		s.bestDesk = true
	}
}

func (s *addrState) discoveryFrom(result bluetooth.ScanResult) *Discovery {
	return &Discovery{
		Address:        result.Address,
		RSSI:           result.RSSI,
		LocalName:      s.bestName,
		HasDeskService: s.bestDesk,
	}
}

func (s *addrState) shouldEmit() bool {
	if !s.sentOnce {
		return true
	}
	return s.bestName != s.lastSentName || s.bestDesk != s.lastSentDesk
}

func (s *addrState) markEmitted() {
	s.sentOnce = true
	s.lastSentName = s.bestName
	s.lastSentDesk = s.bestDesk
}
