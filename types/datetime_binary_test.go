package types

import (
	"bytes"
	"encoding"
	"encoding/gob"
	"testing"
	"time"
)

var (
	_ encoding.BinaryMarshaler   = UTCTime{}
	_ encoding.BinaryUnmarshaler = (*UTCTime)(nil)
)

// Regression (re-audit #2): UTCTime has no exported fields, so binary codecs
// (gob, MessagePack in the base package's Redis cache) lost its value. It must
// round-trip through its binary form, nanoseconds and zero value included.
func TestUTCTimeBinaryRoundTrip(t *testing.T) {
	loc := time.FixedZone("WIB", 7*3600)
	for _, in := range []time.Time{
		time.Date(2026, 12, 30, 9, 12, 13, 456789123, time.UTC),
		time.Date(2026, 12, 30, 16, 12, 13, 1, loc),
		{},
	} {
		b, err := UTCTime(in).MarshalBinary()
		if err != nil {
			t.Fatalf("MarshalBinary(%v): %v", in, err)
		}
		var out UTCTime
		if err := out.UnmarshalBinary(b); err != nil {
			t.Fatalf("UnmarshalBinary(%v): %v", in, err)
		}
		if !time.Time(out).Equal(in) {
			t.Errorf("binary round trip: got %v, want %v", time.Time(out), in)
		}
	}
}

func TestUTCTimeGobRoundTrip(t *testing.T) {
	type row struct {
		At  UTCTime
		Ptr *UTCTime
	}
	at := time.Date(2026, 12, 30, 9, 12, 13, 456789000, time.UTC)
	p := UTCTime(at.Add(time.Minute))
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(row{At: UTCTime(at), Ptr: &p}); err != nil {
		t.Fatalf("gob encode: %v", err)
	}
	var out row
	if err := gob.NewDecoder(&buf).Decode(&out); err != nil {
		t.Fatalf("gob decode: %v", err)
	}
	if !time.Time(out.At).Equal(at) || out.Ptr == nil || !time.Time(*out.Ptr).Equal(time.Time(p)) {
		t.Fatalf("gob round trip lost UTCTime: %+v", out)
	}
}

func TestUTCTimeUnmarshalBinary_Invalid(t *testing.T) {
	var u UTCTime
	if err := u.UnmarshalBinary([]byte{0xff}); err == nil {
		t.Fatal("expected error for invalid binary data")
	}
}
