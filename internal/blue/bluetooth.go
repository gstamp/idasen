package blue

import (
	"time"

	log "github.com/sirupsen/logrus"
	"tinygo.org/x/bluetooth"
)

var adapter = bluetooth.DefaultAdapter

// ConnectToDevice attempts to make a direct bluetooth connection directly to
// a device based on its address. This requires having a pre-defined
// understanding of the device, e.g connected to this adapter already.
func ConnectToDevice(address bluetooth.Address) (*bluetooth.Device, error) {
	if enabledErr := adapter.Enable(); enabledErr != nil {
		return nil, enabledErr
	}

	device, err := adapter.Connect(address, bluetooth.ConnectionParams{
		ConnectionTimeout: bluetooth.NewDuration(10 * time.Second),
	})
	if err != nil {
		return nil, err
	}

	return &device, nil
}

// UniqueScan starts scanning for devices and sends a *Discovery for each
// peripheral. Follow-up advertisements for the same MAC are sent again when
// the label would improve (for example when a complete local name appears
// after the first nameless packet, which is common on BLE).
//
// `done` must be closed to stop the scanning.
func UniqueScan(done chan struct{}) (chan *Discovery, error) {
	if enabledErr := adapter.Enable(); enabledErr != nil {
		return nil, enabledErr
	}

	output := make(chan *Discovery)
	byAddr := map[string]*addrState{}

	// Adapter scan runs in the background and will result in it running
	// forever if not cancelled. This allows us to set up our own channel flow
	// and pipe the data back.
	go func() {
		_ = adapter.Scan(func(a *bluetooth.Adapter, result bluetooth.ScanResult) {
			key := result.Address.String()
			st := byAddr[key]
			if st == nil {
				st = &addrState{}
				byAddr[key] = st
			}
			st.snapshotFrom(result)
			if !st.shouldEmit() {
				return
			}
			d := st.discoveryFrom(result)
			st.markEmitted()
			output <- d
		})
	}()

	// Go and wait until `done` is closed and trigger the stop of the scanning,
	// This should be a clean way to stop the chance of this scanning running
	// forever.
	go func() {
		<-done

		close(output)
		if err := adapter.StopScan(); err != nil {
			log.WithError(err).Error("failed to stop adapter scan")
		}
	}()

	return output, nil
}

// MustParseUUID returns the bluetooth UUID based on the input value otherwise
// panics with the error if it faults.
func MustParseUUID(value string) bluetooth.UUID {
	v, err := bluetooth.ParseUUID(value)

	if err != nil {
		log.Fatal(err)
	}

	return v
}
