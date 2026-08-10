package forge

import "testing"

func TestParseRepositoryURL(t *testing.T) {
	tests := []struct {
		raw  string
		want Repository
	}{
		{"https://forgejo.example.com/marco/example-api.git", Repository{Owner: "marco", Name: "example-api"}},
		{"ssh://git@git.example.com:30222/owner/example.git", Repository{Owner: "owner", Name: "example"}},
	}
	for _, tt := range tests {
		got, err := ParseRepositoryURL(tt.raw)
		if err != nil {
			t.Fatal(err)
		}
		if got != tt.want {
			t.Fatalf("ParseRepositoryURL(%q) = %+v, want %+v", tt.raw, got, tt.want)
		}
	}
}
