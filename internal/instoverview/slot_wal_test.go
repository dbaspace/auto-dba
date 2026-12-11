package instoverview

import "testing"

func TestStorageUsedWithSlotWAL(t *testing.T) {
	const giB = int64(1) << 30
	data := 100 * giB
	if got := StorageUsedWithSlotWAL(data, 1*giB); got != 108*giB {
		t.Fatalf("small slot: got %d want %d", got, 108*giB)
	}
	if got := StorageUsedWithSlotWAL(data, 12*giB); got != 112*giB {
		t.Fatalf("large slot: got %d want %d", got, 112*giB)
	}
	if got := StorageUsedWithSlotWAL(data, 0); got != 108*giB {
		t.Fatalf("no slot: got %d want %d", got, 108*giB)
	}
	if got := StorageUsedWithSlotWAL(data, SlotWALFloorBytes); got != 108*giB {
		t.Fatalf("exact floor: got %d want %d", got, 108*giB)
	}
	if got := StorageUsedWithSlotWAL(data, SlotWALFloorBytes+1); got != data+SlotWALFloorBytes+1 {
		t.Fatalf("just over floor: got %d", got)
	}
}

func TestApplyCloudCapacityUsesSlotAdjustedData(t *testing.T) {
	const giB = int64(1) << 30
	data := StorageUsedWithSlotWAL(100*giB, 12*giB)
	s := &Sample{DataBytes: data, DataKnown: true}
	s.DiskBytes = 200 * giB
	s.DiskKnown = true
	s.StorageRate = float64(s.DataBytes) / float64(s.DiskBytes) * 100
	s.StorageRateKnown = true
	want := float64(112) / 200 * 100
	if s.StorageRate < want-0.01 || s.StorageRate > want+0.01 {
		t.Fatalf("rate=%v want≈%v", s.StorageRate, want)
	}
}
