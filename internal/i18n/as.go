package i18n

import "errors"

func as(err error, target **Error) bool { return errors.As(err, target) }
