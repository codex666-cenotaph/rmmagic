package collect

import (
	"testing"

	"github.com/shirou/gopsutil/v4/disk"
)

func TestSkipVolume(t *testing.T) {
	full := &disk.UsageStat{Total: 100, Used: 100, Free: 0}
	half := &disk.UsageStat{Total: 100, Used: 50, Free: 50}
	cases := []struct {
		p    disk.PartitionStat
		u    *disk.UsageStat
		skip bool
	}{
		{disk.PartitionStat{Mountpoint: "D:", Fstype: "CDFS", Opts: []string{"ro"}}, full, true},
		{disk.PartitionStat{Mountpoint: "D:", Fstype: "UDF", Opts: []string{"ro"}}, full, true},
		{disk.PartitionStat{Mountpoint: "/snap/core/1", Fstype: "squashfs"}, full, true},
		{disk.PartitionStat{Mountpoint: "E:", Fstype: "FAT32", Opts: []string{"ro"}}, full, true},
		{disk.PartitionStat{Mountpoint: "C:", Fstype: "NTFS", Opts: []string{"rw"}}, full, false},
		{disk.PartitionStat{Mountpoint: "E:", Fstype: "FAT32", Opts: []string{"ro"}}, half, false},
		{disk.PartitionStat{Mountpoint: "/", Fstype: "ext4", Opts: []string{"rw"}}, half, false},
	}
	for _, c := range cases {
		if got := skipVolume(c.p, c.u); got != c.skip {
			t.Errorf("%s %s: got %v want %v", c.p.Mountpoint, c.p.Fstype, got, c.skip)
		}
	}
}
