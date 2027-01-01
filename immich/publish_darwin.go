package main

import (
	"encoding/binary"
	"time"

	"golang.org/x/sys/unix"
)

func moveUpload(src string, dir int, leaf string, created, modified time.Time) error {
	// setattrlist takes creation and modification times as two native timespecs.
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_CRTIME | unix.ATTR_CMN_MODTIME}
	buf := make([]byte, 0, 32)
	for _, t := range []time.Time{created, modified} {
		buf = binary.NativeEndian.AppendUint64(buf, uint64(t.Unix()))
		buf = binary.NativeEndian.AppendUint64(buf, uint64(t.Nanosecond()))
	}
	if err := unix.Setattrlist(src, &attrs, buf, unix.FSOPT_NOFOLLOW); err != nil {
		return err
	}
	return unix.RenameatxNp(unix.AT_FDCWD, src, dir, leaf, unix.RENAME_EXCL)
}
