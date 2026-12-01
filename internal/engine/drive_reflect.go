package engine

import "reflect"

// reflectValue is the settable value a pointer points to.
func reflectValue(p any) reflect.Value { return reflect.ValueOf(p).Elem() }
