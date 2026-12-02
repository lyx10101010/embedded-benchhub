package serial

import "reflect"

// handleOf returns the operating system handle inside a go.bug.st port,
// which the library keeps to itself: a pointer to a struct with an
// unsigned "handle" field, as its Windows port is. ok is false for anything
// else, so a library that changes its insides only loses the extras built on
// the handle.
func handleOf(p any) (h uintptr, ok bool) {
	v := reflect.ValueOf(p)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return 0, false
	}
	f := v.Elem().FieldByName("handle")
	if !f.IsValid() || f.Kind() != reflect.Uintptr || f.Uint() == 0 {
		return 0, false
	}
	return uintptr(f.Uint()), true
}
