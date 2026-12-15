package packs

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
)

// Scalar is a monitor value or a threshold: a number or a string. JSON
// numbers and strings map to it directly, so manifests, overrides and
// script output stay plain JSON.
type Scalar struct {
	Num   float64
	Str   string
	IsStr bool
}

// Num and Str build scalars.
func Num(v float64) Scalar { return Scalar{Num: v} }
func Str(v string) Scalar  { return Scalar{Str: v, IsStr: true} }

// NumPtr is a convenience for optional thresholds.
func NumPtr(v float64) *Scalar { s := Num(v); return &s }

func (s Scalar) MarshalJSON() ([]byte, error) {
	if s.IsStr {
		return json.Marshal(s.Str)
	}
	return json.Marshal(s.Num)
}

func (s *Scalar) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '"' {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*s = Str(v)
		return nil
	}
	var v float64
	if err := json.Unmarshal(b, &v); err != nil {
		return errors.New("value must be a number or a string")
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return errors.New("value must be finite")
	}
	*s = Num(v)
	return nil
}

// Type returns ValueNumber or ValueString.
func (s Scalar) Type() string {
	if s.IsStr {
		return ValueString
	}
	return ValueNumber
}

// String formats the scalar plainly (numbers in their shortest form).
func (s Scalar) String() string {
	if s.IsStr {
		return s.Str
	}
	return strconv.FormatFloat(s.Num, 'f', -1, 64)
}

// any returns the scalar as a JSON-friendly Go value for details maps.
func (s Scalar) any() any {
	if s.IsStr {
		return s.Str
	}
	return s.Num
}
