package forge

import (
	"reflect"
	"testing"
)

func TestReviewersOtherThanDropsTheAuthor(t *testing.T) {
	got := reviewersOtherThan([]string{"marco", "Alice", " MARCO "}, "Marco")
	if want := []string{"Alice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reviewersOtherThan() = %v, want %v", got, want)
	}
	if got := reviewersOtherThan([]string{"marco"}, "marco"); len(got) != 0 {
		t.Fatalf("only the author as reviewer should leave none, got %v", got)
	}
}
