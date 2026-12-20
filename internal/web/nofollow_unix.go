//go:build !windows

package web

import "syscall"

const oNoFollow = syscall.O_NOFOLLOW
