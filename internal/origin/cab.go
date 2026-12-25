package origin

import (
	"errors"
	"fmt"
	"time"
)

// Signed is when LVFS signed a cabinet, by the .jcat that goes in it with the signatures
// of its files: the earliest of those that hold. A release that is signed again keeps the
// date of the first time.
func Signed(jcat []byte, files map[string][]byte) (at time.Time, err error) {
	items, err := readJcat(jcat)
	if err != nil {
		return at, err
	}
	why := []error{errUnsigned}
	for _, i := range items {
		data, ok := files[i.ID]
		if !ok || len(data) == 0 {
			continue
		}
		for _, s := range signatures([]jcatItem{i}) {
			t, err := lvfsSigned(s, data, true)
			if err != nil {
				why = append(why, fmt.Errorf("%.100q: %w", i.ID, err))
			} else if at.IsZero() || t.Before(at) {
				at = t
			}
		}
		if len(why) > maxBlobs {
			break
		}
	}
	if at.IsZero() {
		return at, errors.Join(why...)
	}
	return at, nil
}
