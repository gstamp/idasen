package desk

import (
	"testing"
	"time"
)

func TestReferenceInputRefreshesEveryHundredMilliseconds(t *testing.T) {
	lastWriteAt := time.Unix(0, 0)

	if referenceInputDue(lastWriteAt, lastWriteAt.Add(99*time.Millisecond)) {
		t.Fatal("reference input became due before the refresh interval")
	}

	if !referenceInputDue(lastWriteAt, lastWriteAt.Add(100*time.Millisecond)) {
		t.Fatal("reference input was not refreshed at the controller cadence")
	}
}

func TestMetersToBytesEncodesReferenceInputHeight(t *testing.T) {
	got := metersToBytes(1.00)
	want := []byte{0xD8, 0x0E}

	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("metersToBytes(1.00) = %v, want %v", got, want)
	}
}
