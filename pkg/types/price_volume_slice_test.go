package types

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

func TestPriceVolumeSlice_UnmarshalJSON(t *testing.T) {
	t.Run("array of array", func(t *testing.T) {
		input := []byte(`[["19000.0","3.0"],["19111.0","2.0"]]`)
		slice, err := ParsePriceVolumeSliceJSON(input)
		if assert.NoError(t, err) {
			assert.Len(t, slice, 2)
			assert.Equal(t, "19000", slice[0].Price.String())
			assert.Equal(t, "3", slice[0].Volume.String())
		}
	})

	t.Run("array of object", func(t *testing.T) {
		input := []byte(`[{ "Price": "19000.0", "Volume":"3.0"},{"Price": "19111.0","Volume": "2.0" }]`)
		slice, err := ParsePriceVolumeSliceJSON(input)
		if assert.NoError(t, err) {
			assert.Len(t, slice, 2)
			assert.Equal(t, "19000", slice[0].Price.String())
			assert.Equal(t, "3", slice[0].Volume.String())
		}
	})

	t.Run("incomplete entry", func(t *testing.T) {
		for _, input := range []string{`[["19000.0"]]`, `[["19000.0","3.0"],[]]`, `[null]`} {
			var slice PriceVolumeSlice
			assert.Error(t, slice.UnmarshalJSON([]byte(input)), input)
		}
	})

	t.Run("entry formats", func(t *testing.T) {
		// numbers, more than two elements (okx), zero price (kucoin), null and spaces
		input := []byte(` [ ["19000.5","3.0"], [19111, 2.5], ["19112","1","0","4"], ["0","7"], ["19113", null] ] `)
		slice, err := ParsePriceVolumeSliceJSON(input)
		if assert.NoError(t, err) {
			assert.Equal(t, PriceVolumeSlice{
				{Price: fixedpoint.MustNewFromString("19000.5"), Volume: fixedpoint.MustNewFromString("3")},
				{Price: fixedpoint.MustNewFromString("19111"), Volume: fixedpoint.MustNewFromString("2.5")},
				{Price: fixedpoint.MustNewFromString("19112"), Volume: fixedpoint.MustNewFromString("1")},
				{Price: fixedpoint.MustNewFromString("19113"), Volume: fixedpoint.Zero},
			}, slice)
		}
	})

	t.Run("empty", func(t *testing.T) {
		for _, input := range []string{`[]`, `null`} {
			slice, err := ParsePriceVolumeSliceJSON([]byte(input))
			assert.NoError(t, err, input)
			assert.Empty(t, slice, input)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		for _, input := range []string{
			``, `{}`, `"a"`, `1`, `[`, `[["1","2"]`, `[["1","2"]]]`, `[["1","2"],{}]`, `[["1" "2"]]`,
			`[["a","2"]]`, `[["1","b"]]`, `[["1",{}]]`, `[["1",["2"]]]`, `[["1","2","c"]]`, `[["1",true]]`, `["1","2"]`,
		} {
			_, err := ParsePriceVolumeSliceJSON([]byte(input))
			assert.Error(t, err, input)
		}
	})
}

func BenchmarkParsePriceVolumeSliceJSON(b *testing.B) {
	entry := `["48775.73000000","3.51015000"]`
	input := []byte("[" + strings.Repeat(entry+",", 99) + entry + "]")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ParsePriceVolumeSliceJSON(input); err != nil {
			b.Fatal(err)
		}
	}
}

func TestPriceVolumeSlice_Remove(t *testing.T) {
	for _, descending := range []bool{true, false} {
		slice := PriceVolumeSlice{}
		slice = slice.Upsert(PriceVolume{Price: fixedpoint.One}, descending)
		slice = slice.Upsert(PriceVolume{Price: fixedpoint.NewFromInt(3)}, descending)
		slice = slice.Upsert(PriceVolume{Price: fixedpoint.NewFromInt(5)}, descending)
		assert.Equal(t, 3, len(slice), "with descending %v", descending)

		slice = slice.Remove(fixedpoint.NewFromInt(2), descending)
		assert.Equal(t, 3, len(slice), "with descending %v", descending)

		slice = slice.Remove(fixedpoint.NewFromInt(3), descending)
		assert.Equal(t, 2, len(slice), "with descending %v", descending)

		slice = slice.Remove(fixedpoint.NewFromInt(99), descending)
		assert.Equal(t, 2, len(slice), "with descending %v", descending)

		slice = slice.Remove(fixedpoint.Zero, descending)
		assert.Equal(t, 2, len(slice), "with descending %v", descending)
	}
}
