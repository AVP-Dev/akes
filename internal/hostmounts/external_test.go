package hostmounts

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseLinuxMountInfoSelectsDeviceMountsUnderUserMountRoots(t *testing.T) {
	input := `36 25 8:1 / / rw,relatime - ext4 /dev/nvme0n1p1 rw
37 25 8:17 / /media/ava/My\040Disk rw,nosuid - exfat /dev/sdb1 rw
38 25 8:18 / /run/media/ava/USB rw,nosuid - vfat /dev/sdc1 rw
39 25 0:44 / /mnt/share rw,relatime - nfs server:/share rw
40 25 8:19 / /mnt/archive rw,relatime - ext4 /dev/sdd1 rw
`
	got := parseLinuxMountInfo(input)
	want := []linuxMount{
		{mountpoint: "/media/ava/My Disk", source: "/dev/sdb1"},
		{mountpoint: "/run/media/ava/USB", source: "/dev/sdc1"},
		{mountpoint: "/mnt/archive", source: "/dev/sdd1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mount parser returned %v, want %v", got, want)
	}
}

func TestLinuxDeviceIsExternalRequiresRemovableOrUSBMetadata(t *testing.T) {
	sysRoot := t.TempDir()
	makeBlockDevice := func(name, relativeTarget string, removable string) {
		t.Helper()
		target := filepath.Join(sysRoot, "devices", relativeTarget)
		if err := os.MkdirAll(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if removable != "" {
			if err := os.WriteFile(filepath.Join(target, "removable"), []byte(removable), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		class := filepath.Join(sysRoot, "class", "block")
		if err := os.MkdirAll(class, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(class, name)); err != nil {
			t.Fatal(err)
		}
	}
	makeBlockDevice("sdb1", "pci0000/usb1/1-1/block/sdb/sdb1", "")
	makeBlockDevice("sdc1", "pci0000/mmc0/block/mmcblk0/mmcblk0p1", "")
	makeBlockDevice("sdd1", "pci0000/0000/block/sdd/sdd1", "0\n")
	makeBlockDevice("sde1", "pci0000/0001/block/sde/sde1", "1\n")

	for _, tc := range []struct {
		device string
		want   bool
	}{
		{"/dev/sdb1", true},
		{"/dev/sdc1", false},
		{"/dev/sdd1", false},
		{"/dev/sde1", true},
		{"server:/share", false},
		{"/dev/missing1", false},
	} {
		t.Run(tc.device, func(t *testing.T) {
			if got := linuxDeviceIsExternal(tc.device, sysRoot); got != tc.want {
				t.Fatalf("linuxDeviceIsExternal(%q)=%v, want %v", tc.device, got, tc.want)
			}
		})
	}
}

func TestPlistVolumeIsExternalRequiresInternalFalse(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
		want bool
	}{
		{"external", `<plist><dict><key>DeviceIdentifier</key><string>disk4s1</string><key>Internal</key><false/></dict></plist>`, true},
		{"internal", `<plist><dict><key>Internal</key><true/></dict></plist>`, false},
		{"missing field", `<plist><dict><key>DeviceIdentifier</key><string>disk4s1</string></dict></plist>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := plistVolumeIsExternal([]byte(tc.data)); got != tc.want {
				t.Fatalf("plistVolumeIsExternal=%v, want %v", got, tc.want)
			}
		})
	}
}
