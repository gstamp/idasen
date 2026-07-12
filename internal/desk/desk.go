package desk

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	log "github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
	"tinygo.org/x/bluetooth"

	"idasen-desk/internal/blue"
)

var (
	UuidHeight           = blue.MustParseUUID("99fa0021-338a-1024-8a49-009c0215f78a")
	UuidCommand          = blue.MustParseUUID("99fa0002-338a-1024-8a49-009c0215f78a")
	UuidReferenceInput   = blue.MustParseUUID("99fa0031-338a-1024-8a49-009c0215f78a")
	uuidHeightService    = blue.MustParseUUID("99fa0020-338a-1024-8a49-009c0215f78a")
	uuidCommandService   = blue.MustParseUUID("99fa0001-338a-1024-8a49-009c0215f78a")
	uuidReferenceService = blue.MustParseUUID("99fa0030-338a-1024-8a49-009c0215f78a")

	// UuidAdvSvc is advertised by IDÅSEN-class Linak BLE controllers.
	UuidAdvSvc = blue.UuidDeskAdvService
)

const (
	MaxHeight = 1.27
	MinHeight = 0.62

	// The reference input is a controller setpoint and must be refreshed often
	// enough to keep the controller in continuous target-position mode.
	referenceInputInterval  = 100 * time.Millisecond
	windowsDisconnectSettle = 750 * time.Millisecond
)

type Direction int

const (
	UNKNOWN Direction = iota
	UP
	DOWN
)

type Desk struct {
	name    string
	address string

	device                 *bluetooth.Device
	deskService            []bluetooth.DeviceService
	serviceCharacteristics []bluetooth.DeviceCharacteristic
}

func NewDesk(name, address string, connect bool) (*Desk, error) {
	desk := &Desk{
		name:                   name,
		address:                address,
		device:                 nil,
		deskService:            nil,
		serviceCharacteristics: nil,
	}

	if connect {
		return desk, desk.Connect()
	}

	return desk, nil
}

// Connect will attempt to connect to the desk via bluetooth.
func (d *Desk) Connect() (err error) {
	mac, err := bluetooth.ParseMAC(d.address)
	if err != nil {
		return fmt.Errorf("invalid desk address %q: %w", d.address, err)
	}
	address := bluetooth.Address{MACAddress: bluetooth.MACAddress{MAC: mac}}

	if d.device, err = blue.ConnectToDevice(address); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = d.Close()
		}
	}()

	d.serviceCharacteristics = nil
	const discoveryAttempts = 3
	var discoveryErr error
	for attempt := 1; attempt <= discoveryAttempts; attempt++ {
		// A failed WinRT GATT operation can leave the BluetoothLEDevice closed.
		// Retrying discovery on that same object only repeats RO_E_CLOSED, so
		// establish a fresh device/session for every subsequent attempt.
		if attempt > 1 {
			if d.device != nil {
				// The Windows backend may already have disposed a disconnected
				// device from its connection-status callback. Only disconnect a
				// session that still reports itself as live.
				if connected, connectedErr := d.device.Connected(); connectedErr == nil && connected {
					_ = d.device.Disconnect()
				}
			}
			d.device, discoveryErr = blue.ConnectToDevice(address)
			if discoveryErr != nil {
				if attempt == discoveryAttempts {
					return fmt.Errorf("failed to reconnect to desk for service discovery: %w", discoveryErr)
				}
				time.Sleep(500 * time.Millisecond)
				continue
			}
		}

		requiredServices := []bluetooth.UUID{uuidHeightService, uuidCommandService, uuidReferenceService}
		if d.deskService, err = d.device.DiscoverServices(requiredServices); err != nil {
			if attempt == discoveryAttempts {
				return fmt.Errorf("failed to discover desk services: %w", err)
			}
			log.WithError(err).Warnf("service discovery attempt %d/%d failed; reconnecting", attempt, discoveryAttempts)
			time.Sleep(500 * time.Millisecond)
			continue
		}

		characteristics := make([]bluetooth.DeviceCharacteristic, 0)
		discoverErr := func() error {
			for _, service := range d.deskService {
				serviceCharacteristics, serviceErr := service.DiscoverCharacteristics(nil)
				if serviceErr != nil {
					return serviceErr
				}
				characteristics = append(characteristics, serviceCharacteristics...)
			}
			return nil
		}()
		if discoverErr != nil {
			if attempt == discoveryAttempts {
				return fmt.Errorf("failed to discover desk characteristics: %w", discoverErr)
			}
			time.Sleep(500 * time.Millisecond)
			continue
		}

		d.serviceCharacteristics = characteristics
		hasHeight := d.getCharacteristic(UuidHeight) != nil
		hasCommand := d.getCharacteristic(UuidCommand) != nil
		hasReferenceInput := d.getCharacteristic(UuidReferenceInput) != nil
		if !hasHeight || !hasCommand || !hasReferenceInput {
			if attempt == discoveryAttempts {
				return fmt.Errorf(
					"missing required desk characteristics after discovery (height=%t, command=%t, ref_input=%t)",
					hasHeight,
					hasCommand,
					hasReferenceInput,
				)
			}
			log.Warnf(
				"characteristic discovery attempt %d/%d was incomplete (height=%t, command=%t, ref_input=%t); reconnecting",
				attempt, discoveryAttempts, hasHeight, hasCommand, hasReferenceInput,
			)
			time.Sleep(500 * time.Millisecond)
			continue
		}

		break
	}

	_, err = d.GetHeight()
	return err
}

// Close releases the BLE session promptly so a subsequent CLI invocation does
// not race Windows cleaning up the previous WinRT BluetoothLEDevice.
func (d *Desk) Close() error {
	if d.device == nil {
		return nil
	}

	connected, err := d.device.Connected()
	if err != nil || !connected {
		d.device = nil
		return nil
	}

	err = d.device.Disconnect()
	d.device = nil
	if err == nil && runtime.GOOS == "windows" {
		// TinyGo's Windows Disconnect is non-blocking. Keep the process alive
		// briefly so WinRT can release the GATT session before another CLI run.
		time.Sleep(windowsDisconnectSettle)
	}
	return err
}

func (d *Desk) Name() string {
	if d.name == "" {
		return "Desk"
	}

	return d.name
}

// GetHeight returns the current height of the desk by direct 1:1 communication
// and no by a notification. This includes some delay.
func (d *Desk) GetHeight() (float64, error) {
	characteristic := d.getCharacteristic(UuidHeight)

	if characteristic == nil {
		return 0, fmt.Errorf("does not have required characteristic: %s", UuidHeight.String())
	}

	data := make([]byte, 4)
	_, err := characteristic.Read(data)

	return bytesToMeters(data), err
}

// Stop tells the desk to stop moving.
//
// The desk does not stop automatically unless the safety kicks in.
func (d *Desk) Stop() error {
	commandChar := d.getCharacteristic(UuidCommand)
	referenceChar := d.getCharacteristic(UuidReferenceInput)

	commandStop := []byte{0xFF, 0x00}
	commandRefInput := []byte{0x01, 0x80}

	var eg errgroup.Group

	eg.Go(func() error {
		_, err := commandChar.WriteWithoutResponse(commandStop)
		return err
	})

	eg.Go(func() error {
		_, err := referenceChar.WriteWithoutResponse(commandRefInput)
		return err
	})

	return eg.Wait()
}

// Monitor purely listens to the notification events fired by the desk and
// prints them to the display. Existing only on the control+c calls or hard
// exits.
func (d *Desk) Monitor() error {
	heightCharacteristic := d.getCharacteristic(UuidHeight)

	if err := heightCharacteristic.EnableNotifications(func(buf []byte) {
		log.Infof("%f", bytesToMeters(buf))
	}); err != nil {
		return err
	}

	c := make(chan os.Signal, 1)
	signal.Notify(c, os.Interrupt)

	signal.Notify(c, os.Interrupt, syscall.SIGTERM)
	<-c

	return nil
}

// MoveToTarget move the desk to the specified target float value. Within the
// constraints of the device min value and max value.
func (d *Desk) MoveToTarget(target float64) error {
	if target > MaxHeight {
		return fmt.Errorf("provided target (%.2f) exceeds maximum height (%.2f)", target, MaxHeight)
	} else if target < MinHeight {
		return fmt.Errorf("provided target (%.2f) is below minimum height (%.2f)", target, MinHeight)
	}

	heightCharacteristic := d.getCharacteristic(UuidHeight)
	currentHeight, err := d.GetHeight()

	if err != nil {
		return fmt.Errorf("failed to get desk height, %w", err)
	}

	willMoveUp := target > currentHeight
	log.Infof("moving desk from %.2f to %.2f", currentHeight, target)

	var mu sync.RWMutex
	getHeight := func() float64 {
		mu.RLock()
		defer mu.RUnlock()
		return currentHeight
	}

	setHeight := func(value float64) {
		mu.Lock()
		defer mu.Unlock()
		currentHeight = value
	}

	// Use the implemented notification characteristics to get real time
	// updates on the position of the desk. Allowing the loop iteration to only
	// care about directional control.
	if err = heightCharacteristic.EnableNotifications(func(buf []byte) {
		log.Debugf("desk height notification: %f", bytesToMeters(buf))
		setHeight(bytesToMeters(buf))
	}); err != nil {
		return fmt.Errorf("failed to configure desk height notifications, %w", err)
	}

	if err = d.startReferenceMove(); err != nil {
		return fmt.Errorf("failed to start target-position movement, %w", err)
	}
	targetBytes := metersToBytes(target)

	const (
		coastThreshold = 0.015
		doneThreshold  = 0.005
	)

	previousHeight := currentHeight
	commanding := true
	lastReferenceInputAt := time.Now().Add(-referenceInputInterval)
	lastDirectRead := time.Now()
	moveStart := time.Now()
	maxMoveDuration := 30 * time.Second

	for {
		if time.Since(moveStart) > maxMoveDuration {
			d.Stop()
			return fmt.Errorf("move timed out after %.0fs", maxMoveDuration.Seconds())
		}

		loopHeight := getHeight()

		// Fallback: read height directly when BLE notifications are
		// delayed or not arriving at all. Only advance timer on success
		// so that a failed read retries next iteration instead of waiting
		// another 500ms.
		if time.Since(lastDirectRead) >= 500*time.Millisecond {
			if h, err := d.GetHeight(); err == nil {
				if h != loopHeight {
					log.Infof("direct read: %.3f (was %.3f)", h, loopHeight)
				}
				setHeight(h)
				lastDirectRead = time.Now()
				loopHeight = h
			}
		}

		differenceRaw := target - loopHeight
		differenceAbs := math.Abs(differenceRaw)

		log.Debugf("target=%.3f current=%.3f diff=%.4f commanding=%v",
			target, loopHeight, differenceRaw, commanding)

		// The device has a moving action to protect the user if it applies
		// pressure to something when moving. This will result in the desk
		// moving in the opposite direction when the device detects something.
		// Moving out th way. If we detect this, stop.
		//
		// Only check while actively commanding (not during coast / correction).
		if commanding &&
			((loopHeight < previousHeight && willMoveUp) ||
				(loopHeight > previousHeight && !willMoveUp)) &&
			differenceAbs > coastThreshold {
			log.Errorf("stopped moving because desk safety feature kicked in.")
			return deskMoveSafetyKickIn
		}

		// Within final tolerance — stop and wait for stability.
		if differenceAbs <= doneThreshold {
			if stopErr := d.Stop(); stopErr != nil {
				return stopErr
			}

			// Wait for the desk to actually stop moving. The stop command
			// is sent via WriteWithoutResponse (fire-and-forget), and the
			// desk has mechanical inertia, so we must monitor the height
			// until it stabilises before returning.
			stableSamples := 0
			for i := 0; i < 20; i++ {
				time.Sleep(150 * time.Millisecond)
				current := getHeight()
				if math.Abs(current-loopHeight) <= 0.001 {
					stableSamples++
					if stableSamples >= 3 {
						break
					}
					continue
				}
				stableSamples = 0
				loopHeight = current
				if stopErr := d.Stop(); stopErr != nil {
					return stopErr
				}
			}

			log.Infof("reached target of %.3f, actual: %.3f", target, getHeight())
			return nil
		}

		// Keep the controller's target-position mode alive. Unlike the coarse
		// UP/DOWN pulse commands, reference input lets the controller maintain
		// continuous motion and handle deceleration near the target.
		if commanding && referenceInputDue(lastReferenceInputAt, time.Now()) {
			if _, err = d.getCharacteristic(UuidReferenceInput).WriteWithoutResponse(targetBytes); err != nil {
				return errors.Join(err, d.Stop())
			}
			lastReferenceInputAt = time.Now()
			log.Debugf("refreshed target input at height %.3f", loopHeight)
		}

		// Desk height notifications arrive asynchronously. Small pacing here
		// avoids over-commanding movement while waiting for new height samples.
		time.Sleep(100 * time.Millisecond)

		previousHeight = loopHeight
	}
}

func referenceInputDue(lastWriteAt, now time.Time) bool {
	return now.Sub(lastWriteAt) >= referenceInputInterval
}

func (d *Desk) startReferenceMove() error {
	commandChar := d.getCharacteristic(UuidCommand)
	if _, err := commandChar.WriteWithoutResponse([]byte{0xFE, 0x00}); err != nil {
		return err
	}
	if _, err := commandChar.WriteWithoutResponse([]byte{0xFF, 0x00}); err != nil {
		return err
	}
	return nil
}

// MoveDirection Based on the provided direction, the desk will be told to start
// moving up or start moving down. A move action will only occur for a 1-second
// interval, which is configured by the desk.
func (d *Desk) MoveDirection(direction Direction) error {
	actionArgs := []uint8{0x47, 0x00}

	if direction == DOWN {
		actionArgs = []uint8{0x46, 0x00}
	}

	if _, err := d.getCharacteristic(UuidCommand).WriteWithoutResponse(actionArgs); err != nil {
		return fmt.Errorf("%s: %w", bluetoothError.Error(), err)
	}

	return nil
}

func (d *Desk) getCharacteristic(uuid bluetooth.UUID) *bluetooth.DeviceCharacteristic {
	for _, characteristic := range d.serviceCharacteristics {
		if characteristic.UUID() == uuid {
			return &characteristic
		}
	}

	return nil
}

// Converts the raw height response from the desk into meters.
func bytesToMeters(raw []uint8) float64 {
	var highByte int
	var lowByte int

	highByte = int(raw[1])
	lowByte = int(raw[0])

	number := (highByte << 8) + lowByte
	return (float64(number) / 10000.0) + MinHeight
}

// Converts meters into the little-endian reference input understood by the
// desk controller.
func metersToBytes(meters float64) []byte {
	raw := uint16((meters - MinHeight) * 10000)
	return []byte{byte(raw), byte(raw >> 8)}
}
