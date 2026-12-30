package util

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUnmarshalRawArray(t *testing.T) {
	type entry struct {
		Name   string // not in the array
		ID     int
		Price  json.Number
		Active *bool
	}

	raws := func(elements ...string) (arr []json.RawMessage) {
		for _, e := range elements {
			arr = append(arr, json.RawMessage(e))
		}
		return arr
	}

	t.Run("skip fields", func(t *testing.T) {
		e := entry{Name: "foo"}
		assert.NoError(t, UnmarshalRawArray(raws("1", "2.5", "true"), &e, 1))
		active := true
		assert.Equal(t, entry{Name: "foo", ID: 1, Price: "2.5", Active: &active}, e)
	})

	t.Run("null pointer and extra element", func(t *testing.T) {
		var e entry
		assert.NoError(t, UnmarshalRawArray(raws("1", "2.5", "null", "99"), &e, 1))
		assert.Equal(t, entry{ID: 1, Price: "2.5"}, e)
	})

	t.Run("errors", func(t *testing.T) {
		var e entry
		assert.Error(t, UnmarshalRawArray(raws("1", "2.5"), &e, 1), "insufficient elements")
		assert.Error(t, UnmarshalRawArray(raws(`"a"`, "2.5", "true"), &e, 1), "wrong type")
		assert.Error(t, UnmarshalRawArray(raws("1", "2.5", "true"), e, 1), "not a pointer")
	})
}
