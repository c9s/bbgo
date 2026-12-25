package bullishapi

import (
	"net/url"
	"time"
)

// datetimeLayout is the ISO 8601 format with milliseconds of the datetime filters.
const datetimeLayout = "2006-01-02T15:04:05.000Z"

// FormatDatetime formats t for a createdAtDatetime filter.
func FormatDatetime(t time.Time) string {
	return t.UTC().Format(datetimeLayout)
}

// Links are the cursors of a paginated response, present when it is requested with
// _metaData=true.
type Links struct {
	Next     *string `json:"next"`
	Previous *string `json:"previous"`
}

// NextPage returns the _nextPage cursor of the next page, or "" on the last page.
func (l Links) NextPage() string {
	return cursorOf(l.Next, "_nextPage")
}

// PreviousPage returns the _previousPage cursor of the previous page, or "" on the first page.
func (l Links) PreviousPage() string {
	return cursorOf(l.Previous, "_previousPage")
}

func cursorOf(link *string, param string) string {
	if link == nil || *link == "" {
		return ""
	}

	u, err := url.Parse(*link)
	if err != nil {
		return ""
	}

	return u.Query().Get(param)
}
