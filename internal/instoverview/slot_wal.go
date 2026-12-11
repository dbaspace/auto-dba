package instoverview

// SlotWALFloorBytes 是复制槽保留 WAL 的计入下限：所有槽都小于该值（含无槽）时按此值加到已用存储。
const SlotWALFloorBytes int64 = 8 << 30

// StorageUsedWithSlotWAL 已用存储 = 库文件合计 + max(8GiB, 当前最大槽保留 WAL)。
// maxSlotBytes 为各槽 pg_wal_lsn_diff(当前 WAL, restart_lsn) 的最大值；无槽时为 0。
func StorageUsedWithSlotWAL(dataBytes, maxSlotBytes int64) int64 {
	if dataBytes < 0 {
		dataBytes = 0
	}
	if maxSlotBytes < 0 {
		maxSlotBytes = 0
	}
	wal := SlotWALFloorBytes
	if maxSlotBytes > wal {
		wal = maxSlotBytes
	}
	return dataBytes + wal
}
