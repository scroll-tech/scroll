package watcher

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCutAtBlock(t *testing.T) {
	cut := func(last uint64, ends ...uint64) (int, bool) {
		return cutAtBlock(len(ends), last, func(i int) uint64 { return ends[i] })
	}
	check := func(wantCut int, wantReached bool, last uint64, ends ...uint64) {
		t.Helper()
		gotCut, gotReached := cut(last, ends...)
		assert.Equal(t, wantCut, gotCut)
		assert.Equal(t, wantReached, gotReached)
	}

	// every item ends before X: keep all, wait for more
	check(3, false, 100, 10, 20, 30)
	// an item ends exactly at X: keep up to it, propose now
	check(2, true, 20, 10, 20, 30)
	check(1, true, 10, 10)
	// the next item ends after X (it crosses X): keep the items before it, do not force
	check(1, false, 15, 10, 20)
	// the first item is already after X: keep nothing
	check(0, false, 5, 10, 20)
	// nothing to cut
	check(0, false, 5)
}
