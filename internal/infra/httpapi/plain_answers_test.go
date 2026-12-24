package web

import (
	"encoding/json"
	"reflect"
	"testing"

	"google.golang.org/protobuf/proto"
)

// samePlain checks that answer is sent as the JSON of before, the struct that
// was sent before the Proto type.
func samePlain(t *testing.T, before any, answer proto.Message) {
	t.Helper()
	want, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	got, err := appendPlain(nil, answer.ProtoReflect())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decodeAny(t, got), decodeAny(t, want)) {
		t.Errorf("%s:\n got %s\nwant %s", answer.ProtoReflect().Descriptor().Name(), got, want)
	}
}

// samePlainFor is samePlain for a source with every field set, and for an
// empty one. empty sets what is never empty.
func samePlainFor[S, B any, M proto.Message](t *testing.T, before func(S) B, answer func(S) M, empty S) {
	t.Helper()
	for _, src := range []S{filled[S](), empty} {
		samePlain(t, before(src), answer(src))
	}
}

func same[T any](v T) T { return v }
