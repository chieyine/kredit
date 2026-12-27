// Package paging marks where a page of a list ended. The mark carries the sort
// position itself, so a row that changes state between two pages cannot move it.
package paging

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Size is the number of rows on a page.
const Size = 200

var ErrInvalid = errors.New("page mark is invalid")

// Cursor is the position of the last row read. First says whether that row was
// in the group the list shows first.
type Cursor struct {
	First bool
	At    time.Time
	ID    string
}

// String keeps microseconds, the precision PostgreSQL stores.
func (c Cursor) String() string {
	group := "0"
	if c.First {
		group = "1"
	}
	return group + "." + strconv.FormatInt(c.At.UnixMicro(), 10) + "." + c.ID
}

// Parse reads the mark of an earlier page. No mark means the first page.
func Parse(value string) (*Cursor, error) {
	if value == "" {
		return nil, nil
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 || (parts[0] != "0" && parts[0] != "1") || uuid.Validate(parts[2]) != nil {
		return nil, ErrInvalid
	}
	at, err := strconv.ParseInt(parts[1], 10, 64)
	// Year 9999 bounds what a timestamp column can be compared with.
	if err != nil || at < 0 || at > 253402300799_000000 {
		return nil, ErrInvalid
	}
	return &Cursor{First: parts[0] == "1", At: time.UnixMicro(at).UTC(), ID: parts[2]}, nil
}
