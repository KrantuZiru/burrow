//go:build !windows

package dragout

import "errors"

const Supported = false

func Drag(window uintptr, src Source) error { return errors.ErrUnsupported }
