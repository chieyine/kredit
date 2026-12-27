package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestDumpIsReadBackBeforeItCounts(t *testing.T) {
	command := func(script string) *exec.Cmd { return exec.CommandContext(t.Context(), "sh", "-c", script) }
	var archive bytes.Buffer
	if err := dumpVerified(command("printf dump"), command(`[ "$(cat)" = dump ]`), &archive); err != nil || archive.String() != "dump" {
		t.Fatalf("sound dump refused: %q %v", archive.String(), err)
	}
	for name, commands := range map[string][2]string{
		"unreadable dump that exited cleanly": {"printf dum", `[ "$(cat)" = dump ]`},
		"failed dump that read back":          {"printf dump; exit 1", "cat >/dev/null"},
		"reader that stopped early":           {"head -c 1000000 /dev/zero", "exit 1"},
	} {
		if err := dumpVerified(command(commands[0]), command(commands[1]), io.Discard); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// A reader that has seen enough may leave before the last bytes.
	if err := dumpVerified(command("head -c 1000000 /dev/zero"), command("exit 0"), io.Discard); err != nil {
		t.Fatal(err)
	}
}

func TestUploadBudgetGrowsWithTheArchive(t *testing.T) {
	if uploadBudget(1) != 5*time.Minute || uploadBudget(5<<30) < 2*time.Hour || uploadBudget(1<<40) != longestUpload {
		t.Fatal("upload time does not follow the archive size")
	}
}

type zeros struct{}

func (zeros) ReadAt(p []byte, _ int64) (int, error) { return len(p), nil }

type fakeStore struct {
	single, aborted, completed bool
	parts                      int
	received                   int64
	failPart                   int
	lose                       int64
}

func (f *fakeStore) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	n, err := io.Copy(io.Discard, in.Body)
	f.single, f.received = true, n
	return &s3.PutObjectOutput{}, err
}
func (f *fakeStore) CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String("u")}, nil
}
func (f *fakeStore) UploadPart(_ context.Context, in *s3.UploadPartInput, _ ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	f.parts++
	if f.parts == f.failPart || int(*in.PartNumber) != f.parts {
		return nil, errors.New("part refused")
	}
	f.received += *in.ContentLength
	return &s3.UploadPartOutput{ETag: aws.String("e")}, nil
}
func (f *fakeStore) CompleteMultipartUpload(_ context.Context, in *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	f.completed = len(in.MultipartUpload.Parts) == f.parts
	return &s3.CompleteMultipartUploadOutput{}, nil
}
func (f *fakeStore) AbortMultipartUpload(context.Context, *s3.AbortMultipartUploadInput, ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	f.aborted = true
	return &s3.AbortMultipartUploadOutput{}, nil
}
func (f *fakeStore) HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(f.received - f.lose)}, nil
}

func TestArchivesAreUploadedWholeOrNotAtAll(t *testing.T) {
	small := &fakeStore{}
	if err := uploadArchive(t.Context(), small, "b", "k", strings.NewReader("data"), 4, nil); err != nil || !small.single {
		t.Fatalf("small archive: %+v %v", small, err)
	}
	const size = 6<<30 + 1
	large := &fakeStore{}
	if err := uploadArchive(t.Context(), large, "b", "k", zeros{}, size, nil); err != nil || large.single || !large.completed || large.received != size {
		t.Fatalf("archive above the single request limit: %+v %v", large, err)
	}
	broken := &fakeStore{failPart: 3}
	if err := uploadArchive(t.Context(), broken, "b", "k", zeros{}, size, nil); err == nil || !broken.aborted || broken.completed {
		t.Fatalf("failed upload left behind: %+v %v", broken, err)
	}
	if err := uploadArchive(t.Context(), &fakeStore{lose: 1}, "b", "k", strings.NewReader("data"), 4, nil); err == nil {
		t.Fatal("a short stored archive counted as a backup")
	}
}
