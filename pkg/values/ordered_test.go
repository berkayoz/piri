package values

import "testing"

func TestOrderedRoundTrip(t *testing.T) {
	v, err := Parse("a.yaml", []byte("z: 1\na:\n  y: null\n  b: [1, {q: 2, c: 3}]\n\"x.y\": s\n"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := v.MarshalOrderedJSON()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"z":1,"a":{"y":null,"b":[1,{"q":2,"c":3}]},"x.y":"s"}`
	if string(b) != want {
		t.Fatalf("got %s, want %s", b, want)
	}
	back, err := ParseStored(b, "revision 3")
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := back.MarshalOrderedJSON()
	if string(b2) != want {
		t.Fatalf("round trip: got %s", b2)
	}
	if _, ok := back.Data["a"].(map[string]any)["y"]; !ok {
		t.Fatal("null marker lost")
	}
}
