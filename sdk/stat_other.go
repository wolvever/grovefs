//go:build !darwin && !linux

package packfs

import (
	"os"
	"reflect"
	"sync"
)

var layouts sync.Map

func statFields(t reflect.Type) [5]int {
	if cached, ok := layouts.Load(t); ok {
		return cached.([5]int)
	}
	var fields [5]int
	for i, name := range []string{"Dev", "Ino", "Ctim", "Ctimespec", "CreationTime"} {
		if f, ok := t.FieldByName(name); ok && len(f.Index) == 1 {
			fields[i] = f.Index[0] + 1
		}
	}
	layouts.Store(t, fields)
	return fields
}

func identity(info os.FileInfo) (out [5]uint64) {
	v := reflect.Indirect(reflect.ValueOf(info.Sys()))
	if !v.IsValid() || v.Kind() != reflect.Struct {
		return
	}
	for i, pos := range statFields(v.Type()) {
		if pos == 0 {
			continue
		}
		f := v.Field(pos - 1)
		if f.Kind() == reflect.Struct && f.NumField() >= 2 {
			a, b := f.Field(0), f.Field(1)
			if a.CanInt() && b.CanInt() {
				out[2], out[3] = uint64(a.Int()), uint64(b.Int())
			}
			if a.CanUint() && b.CanUint() {
				out[4] = a.Uint() | (b.Uint() << 32)
			}
		} else if f.CanUint() {
			out[i] = f.Uint()
		} else if f.CanInt() {
			out[i] = uint64(f.Int())
		}
	}
	return
}
