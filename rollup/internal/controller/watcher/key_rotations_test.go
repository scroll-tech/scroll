package watcher

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRotationCut(t *testing.T) {
	type span struct {
		first, last uint64
		ok          bool
	}
	cut := func(boundaries []uint64, spans ...span) int {
		return rotationCut(len(spans), boundaries, func(i int) (uint64, uint64, bool) {
			return spans[i].first, spans[i].last, spans[i].ok
		})
	}
	none := span{}

	// no rotation: keep everything
	assert.Equal(t, 3, cut(nil, span{1, 2, true}, none, span{3, 9, true}))
	// messages 10..12 under the old key, then 13.. under the new one: cut before the second item
	assert.Equal(t, 1, cut([]uint64{13}, span{10, 12, true}, span{13, 14, true}))
	// items without messages do not cut, on either side
	assert.Equal(t, 2, cut([]uint64{13}, span{10, 12, true}, none, span{13, 13, true}, none))
	// the first message at the boundary belongs to the new key: no cut
	assert.Equal(t, 2, cut([]uint64{13}, span{13, 13, true}, span{14, 20, true}))
	// a single item across a rotation cannot be split
	assert.Equal(t, 0, cut([]uint64{13}, span{12, 13, true}))
	// a later rotation after the group: no cut
	assert.Equal(t, 2, cut([]uint64{5, 40}, span{10, 12, true}, span{13, 30, true}))
}
