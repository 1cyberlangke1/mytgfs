package telegramstore

import (
	"bytes"
	"context"
	"testing"

	"github.com/gotd/td/tg"
)

// benchUploadAPI is a zero-allocation upload stub so BenchmarkSendParts measures
// sendParts overhead rather than fakeAPI slice growth or mutex contention.
type benchUploadAPI struct {
	*fakeAPI
}

func (b *benchUploadAPI) UploadSaveFilePart(context.Context, *tg.UploadSaveFilePartRequest) (bool, error) {
	return true, nil
}

func (b *benchUploadAPI) UploadSaveBigFilePart(context.Context, *tg.UploadSaveBigFilePartRequest) (bool, error) {
	return true, nil
}

func BenchmarkSendParts(b *testing.B) {
	const size = 4 * uploadMaxPartSize
	partSize := uploadPartSizeFor(size)
	total := partsOf(size, partSize)

	api := &benchUploadAPI{fakeAPI: newFakeAPI()}
	s := New(api, 42)
	s.SetInterval(0)
	s.SetParallel(4)

	payload := bytes.Repeat([]byte("a"), size)
	reader := bytes.NewReader(payload)
	resume := &UploadResume{
		FileID:     123456,
		PartSize:   partSize,
		TotalParts: total,
	}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		done := make(map[int]bool, total)
		if err := s.sendParts(ctx, reader, size, resume, done, "", nil); err != nil {
			b.Fatal(err)
		}
	}
}
