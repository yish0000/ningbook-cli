//go:build !windows

package main

import "os"

var replaceFile = os.Rename
