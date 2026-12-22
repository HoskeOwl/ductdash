package icons

import "testing"

func TestTileForeground(t *testing.T) {
	tests := []struct {
		bg, want string
	}{
		{"#a1dbff", "#17172b"}, // a light tile from the palette
		{"#ffe08a", "#17172b"},
		{"#ffffff", "#17172b"},
		{"#000000", "#ffffff"},
		{"#151631", "#ffffff"},
		{"#7b5cff", "#ffffff"},
		{"", "#17172b"},        // the color is not set
		{"#zzzzzz", "#17172b"}, // garbage
	}
	for _, tt := range tests {
		if got := TileForeground(tt.bg); got != tt.want {
			t.Errorf("TileForeground(%q) = %q, want %q", tt.bg, got, tt.want)
		}
	}
}

func TestValid(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{
		{"", true},
		{"builtin:router", true},
		{"builtin:nope", false},
		{"card-12.svg", true},
		{"card-1.png", true},
		{"card-0.svg", false},
		{"card-1.exe", false},
		{"../card-1.svg", false},
		{"router", false},
	}
	for _, tt := range tests {
		if got := Valid(tt.name); got != tt.want {
			t.Errorf("Valid(%q) = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestBuiltinHasFallback(t *testing.T) {
	if _, ok := BuiltinSVG(Fallback); !ok {
		t.Fatalf("нет встроенной иконки %q", Fallback)
	}
	if n := len(BuiltinNames()); n != 19 {
		t.Fatalf("встроенных иконок %d, ожидалось 19", n)
	}
}
