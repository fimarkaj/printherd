// Package discovery finds Prusa printers on USB and gives each one a stable
// key: its USB serial number, or its physical USB port path when two
// printers report the same serial.
//
// It reads Linux sysfs and /dev/serial/by-id. Both roots are injectable so
// tests run against fake directory trees on any OS.
package discovery

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// PrusaVendorID is Prusa Research's USB vendor ID.
const PrusaVendorID = "2c99"

// Interval is how often Watch scans by default.
const Interval = 3 * time.Second

// Device is one Prusa printer found on USB.
type Device struct {
	// Key identifies the printer in config: SerialNumber, or USBPortPath
	// when the serial is empty or shared with another connected device.
	Key string
	// SerialNumber is the USB iSerial string; it may be empty.
	SerialNumber string
	// USBPortPath is the sysfs name of the USB device, such as "1-1.3",
	// which names the physical hub port it is plugged into.
	USBPortPath string
	// DevPath is the serial device to open: the /dev/serial/by-id link when
	// it points at this device and the serial is unique, else /dev/ttyACMn.
	DevPath string
}

// Scanner scans one sysfs tree and one /dev tree.
type Scanner struct {
	// SysRoot is where sysfs is mounted; normally "/sys".
	SysRoot string
	// DevRoot is the device directory; normally "/dev".
	DevRoot string
}

// System is the scanner for the running machine.
var System = Scanner{SysRoot: "/sys", DevRoot: "/dev"}

// Scan returns the Prusa printers on this machine. On anything but Linux it
// returns an empty list and no error.
func Scan() ([]Device, error) {
	if runtime.GOOS != "linux" {
		return nil, nil
	}
	return System.Scan()
}

// Scan lists every USB device under SysRoot with vendor 2c99 that has a tty,
// sorted by USBPortPath. A missing sysfs or /dev/serial/by-id directory
// means no printers, not an error.
func (s Scanner) Scan() ([]Device, error) {
	base := filepath.Join(s.SysRoot, "bus", "usb", "devices")
	entries, err := os.ReadDir(base)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var devs []Device
	for _, e := range entries {
		name := e.Name()
		// Interfaces ("1-1.3:1.0") and root hubs ("usb1") are not devices
		// a printer can be.
		if strings.Contains(name, ":") || strings.HasPrefix(name, "usb") {
			continue
		}
		dir := filepath.Join(base, name)
		if !strings.EqualFold(readAttr(dir, "idVendor"), PrusaVendorID) {
			continue
		}
		tty := findTTY(dir)
		if tty == "" {
			continue // the CDC-ACM driver has not bound yet
		}
		devs = append(devs, Device{
			SerialNumber: readAttr(dir, "serial"),
			USBPortPath:  name,
			DevPath:      filepath.Join(s.DevRoot, tty),
		})
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].USBPortPath < devs[j].USBPortPath })

	count := map[string]int{}
	for _, d := range devs {
		count[d.SerialNumber]++
	}
	byID := s.byID()
	for i := range devs {
		d := &devs[i]
		if d.SerialNumber == "" || count[d.SerialNumber] > 1 {
			// udev's by-id names collide too, so keep the kernel name.
			d.Key = d.USBPortPath
			continue
		}
		d.Key = d.SerialNumber
		if link, ok := byID[filepath.Base(d.DevPath)]; ok {
			d.DevPath = link
		}
	}
	return devs, nil
}

// readAttr returns a sysfs attribute's value without surrounding space.
func readAttr(dir, attr string) string {
	b, err := os.ReadFile(filepath.Join(dir, attr))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// findTTY returns the tty name ("ttyACM0") under one of the device's
// interface directories, <dir>/<name>:<cfg>.<if>/tty/<tty>, or "". It
// checks every subdirectory rather than matching the "name:" prefix: a
// printer has no child devices, and fake trees on Windows cannot use ':'.
func findTTY(dir string) string {
	subs, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, sub := range subs { // ReadDir sorts by name
		ttys, err := os.ReadDir(filepath.Join(dir, sub.Name(), "tty"))
		if err != nil {
			continue
		}
		for _, t := range ttys {
			if strings.HasPrefix(t.Name(), "tty") {
				return t.Name()
			}
		}
	}
	return ""
}

// byID maps tty names to their /dev/serial/by-id links.
func (s Scanner) byID() map[string]string {
	dir := filepath.Join(s.DevRoot, "serial", "by-id")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	m := map[string]string{}
	for _, e := range entries {
		link := filepath.Join(dir, e.Name())
		target, err := os.Readlink(link)
		if err != nil {
			continue
		}
		m[filepath.Base(target)] = link
	}
	return m
}

// Watch scans every interval (Interval if zero) until ctx ends, sending
// each result on the returned channel, starting with an immediate scan.
// Failed scans are reported through onErr if it is not nil and are
// otherwise skipped. A reader that falls behind gets only the latest list.
// The channel is closed when ctx ends.
func Watch(ctx context.Context, interval time.Duration, scan func() ([]Device, error), onErr func(error)) <-chan []Device {
	if interval <= 0 {
		interval = Interval
	}
	out := make(chan []Device, 1)
	go func() {
		defer close(out)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			devs, err := scan()
			if err != nil {
				if onErr != nil {
					onErr(err)
				}
			} else {
				select {
				case <-out: // drop the stale list
				default:
				}
				out <- devs
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return out
}
