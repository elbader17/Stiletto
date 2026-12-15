package photo

import (
	"testing"

	"stiletto/internal/spec"
)

func TestImageWorkerBudget(t *testing.T) {
	for _, tc := range []struct {
		workers, pageMiB int
		fileSize         string
		want             int
	}{
		{1, 4, "1MB", 1}, {64, 4, "5MB", 8}, {12, 16, "8MB", 4}, {8, 128, "80MB", 1},
	} {
		s := spec.Spec{
			Limits: spec.Limits{Workers: tc.workers, Bytes: int64(tc.pageMiB) << 20},
			Assets: &spec.Assets{Images: spec.Images{MaxSize: tc.fileSize}},
		}
		if got := imageWorkers(s); got != tc.want {
			t.Errorf("%+v got %d", tc, got)
		}
	}
}
