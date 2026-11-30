package sandbox

import (
	"context"
	"reflect"
	"testing"
)

func TestReadDiskUsage(t *testing.T) {
	var got []string
	run := func(_ context.Context, args ...string) ([]byte, error) {
		got = args
		return []byte("Filesystem     1024-blocks    Used Available Capacity Mounted on\noverlay           20511312 3879932  15567472      20% /\n"), nil
	}
	usage, err := ReadDiskUsage(context.Background(), run, "box")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"exec", "box", "--", "df", "-Pk", "/"}) {
		t.Fatalf("args: %v", got)
	}
	if usage.Used != 3879932*1024 || usage.Total != 20511312*1024 {
		t.Fatalf("%+v", usage)
	}
}

func TestParseDiskUsageRejectsOtherOutput(t *testing.T) {
	for _, input := range []string{"", "Filesystem 1024-blocks Used\n", "header\noverlay lots some 1 1% /\n"} {
		if _, err := ParseDiskUsage([]byte(input)); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
}
