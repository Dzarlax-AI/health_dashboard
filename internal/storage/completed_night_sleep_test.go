package storage

import "testing"

func TestNightSleepSourcePriorityMatchesSleepAggregationPolicy(t *testing.T) {
	if nightSleepSourceRank(nil, "Apple Watch Ultra") >= nightSleepSourceRank(nil, "iPhone") {
		t.Fatal("Apple Watch must outrank iPhone")
	}
	if nightSleepSourceRank(nil, "iPhone") >= nightSleepSourceRank(nil, "RingConn") {
		t.Fatal("iPhone must outrank RingConn")
	}
	if nightSleepSourceRank(nil, "RingConn") >= nightSleepSourceRank(nil, "Other tracker") {
		t.Fatal("RingConn must outrank an unclassified tracker")
	}
}
