package store

import (
	"errors"
	"strconv"
)

// activityRead is the meta key of the newest notice the user has read.
const activityRead = "activity_read_seq"

// ActivityRead is the number of the newest notice the user has read.
func (r Reader) ActivityRead() (int64, error) {
	v, err := r.Meta(activityRead)
	if errors.Is(err, ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(v, 10, 64)
}

// PutActivityRead keeps it.
func (t *Tx) PutActivityRead(seq int64) error {
	return t.PutMeta(activityRead, strconv.FormatInt(seq, 10))
}
