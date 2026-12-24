package discovery

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

// ifaceSep stands in for the ':' in sysfs interface names, which Windows
// file names cannot hold.
var ifaceSep = func() string {
	if runtime.GOOS == "windows" {
		return "_"
	}
	return ":"
}()

// fakeUSB adds a USB device to a fake sysfs tree. tty "" means no tty bound.
func fakeUSB(t *testing.T, sys, port, vendor, serial, tty string) {
	t.Helper()
	dev := filepath.Join(sys, "bus", "usb", "devices", port)
	write := func(name, val string) {
		if err := os.WriteFile(filepath.Join(dev, name), []byte(val+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(dev, 0o755); err != nil {
		t.Fatal(err)
	}
	write("idVendor", vendor)
	write("idProduct", "0002")
	if serial != "" {
		write("serial", serial)
	}
	// Interface 1.0 is the CDC control interface and has the tty, as on
	// the Einsy's ATmega32U2. Interface 1.1 (data) has none.
	if err := os.MkdirAll(filepath.Join(dev, port+ifaceSep+"1.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if tty != "" {
		if err := os.MkdirAll(filepath.Join(dev, port+ifaceSep+"1.0", "tty", tty), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// sysfs also lists every interface as its own entry.
	if err := os.MkdirAll(filepath.Join(sys, "bus", "usb", "devices", port+ifaceSep+"1.0"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestScanDuplicateSerialFallsBackToPortPath(t *testing.T) {
	root := t.TempDir()
	sys := filepath.Join(root, "sys")
	dev := filepath.Join(root, "dev")
	fakeUSB(t, sys, "1-1.1", "2c99", "CZPX0001", "ttyACM0")
	fakeUSB(t, sys, "1-1.2", "2c99", "CZPX0042", "ttyACM1")
	fakeUSB(t, sys, "1-1.3", "2C99", "CZPX0042", "ttyACM2") // same serial, upper-case vendor
	fakeUSB(t, sys, "1-1.4", "2c99", "", "ttyACM3")         // no serial at all
	fakeUSB(t, sys, "1-1.5", "0403", "FTDI123", "ttyUSB0")  // not Prusa
	fakeUSB(t, sys, "1-1.6", "2c99", "CZPX0077", "")        // driver not bound yet
	if err := os.MkdirAll(filepath.Join(sys, "bus", "usb", "devices", "usb1"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(sys, "bus", "usb", "devices", "usb1", "idVendor"), []byte("1d6b\n"), 0o644)

	got, err := Scanner{SysRoot: sys, DevRoot: dev}.Scan()
	if err != nil {
		t.Fatal(err)
	}
	want := []Device{
		{Key: "CZPX0001", SerialNumber: "CZPX0001", USBPortPath: "1-1.1", DevPath: filepath.Join(dev, "ttyACM0")},
		{Key: "1-1.2", SerialNumber: "CZPX0042", USBPortPath: "1-1.2", DevPath: filepath.Join(dev, "ttyACM1")},
		{Key: "1-1.3", SerialNumber: "CZPX0042", USBPortPath: "1-1.3", DevPath: filepath.Join(dev, "ttyACM2")},
		{Key: "1-1.4", SerialNumber: "", USBPortPath: "1-1.4", DevPath: filepath.Join(dev, "ttyACM3")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Scan:\n got %+v\nwant %+v", got, want)
	}
}

func TestScanUsesByIDLinkForUniqueSerial(t *testing.T) {
	root := t.TempDir()
	sys := filepath.Join(root, "sys")
	dev := filepath.Join(root, "dev")
	fakeUSB(t, sys, "1-1.1", "2c99", "CZPX0001", "ttyACM0")
	byID := filepath.Join(dev, "serial", "by-id")
	if err := os.MkdirAll(byID, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(byID, "usb-Prusa_Research__prusa3d.com__Original_Prusa_i3_MK3_CZPX0001-if00")
	if err := os.Symlink("../../ttyACM0", link); err != nil {
		t.Skipf("symlinks not available here: %v", err)
	}
	got, err := Scanner{SysRoot: sys, DevRoot: dev}.Scan()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].DevPath != link || got[0].Key != "CZPX0001" {
		t.Errorf("Scan = %+v, want DevPath %s", got, link)
	}
}

func TestScanMissingSysfs(t *testing.T) {
	got, err := Scanner{SysRoot: filepath.Join(t.TempDir(), "nope"), DevRoot: "/dev"}.Scan()
	if err != nil || len(got) != 0 {
		t.Errorf("Scan = %v, %v; want empty, nil", got, err)
	}
}

func TestScanNonLinuxIsEmpty(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("only meaningful off Linux")
	}
	got, err := Scan()
	if err != nil || len(got) != 0 {
		t.Errorf("Scan = %v, %v; want empty, nil", got, err)
	}
}

func TestWatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	calls := 0
	scan := func() ([]Device, error) {
		calls++
		if calls == 2 {
			return nil, errors.New("boom")
		}
		return []Device{{Key: "K", USBPortPath: "1-1"}}, nil
	}
	var errs []error
	ch := Watch(ctx, 5*time.Millisecond, scan, func(err error) { errs = append(errs, err) })
	for i := 0; i < 3; i++ {
		select {
		case devs := <-ch:
			if len(devs) != 1 || devs[0].Key != "K" {
				t.Fatalf("got %+v", devs)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("no scan result")
		}
	}
	cancel()
	for range ch {
	}
	if len(errs) == 0 {
		t.Error("scan error not reported")
	}
}
