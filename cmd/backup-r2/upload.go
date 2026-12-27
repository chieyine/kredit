package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// dumpVerified streams one dump to the archive and, at the same time, through
// pg_restore. The archive is encrypted for a key this server does not hold, so
// this is the only moment its contents can be checked, and no readable copy is
// ever written to disk.
func dumpVerified(dump, verify *exec.Cmd, archive io.Writer) error {
	input, err := verify.StdinPipe()
	if err != nil {
		return err
	}
	if err = verify.Start(); err != nil {
		return fmt.Errorf("start dump verification: %w", err)
	}
	dump.Stdout = io.MultiWriter(archive, &untilClosed{writer: input})
	dumpErr := dump.Run()
	_ = input.Close()
	if err = verify.Wait(); err != nil {
		err = fmt.Errorf("the dump could not be read back: %w", err)
	}
	return errors.Join(dumpErr, err)
}

// untilClosed stops writing once the reader has gone. Its exit status, not the
// broken pipe, says whether the dump was sound.
type untilClosed struct {
	writer io.Writer
	closed bool
}

func (w *untilClosed) Write(p []byte) (int, error) {
	if !w.closed {
		if _, err := w.writer.Write(p); err != nil {
			w.closed = true
		}
	}
	return len(p), nil
}

const (
	// One request may carry at most 5 GiB. Larger archives go in parts.
	singleUploadLimit = 1 << 30
	uploadPartSize    = 64 << 20
	// The slowest upload still worth waiting for, and the longest wait. The
	// systemd unit allows a little more than the total of every step.
	slowestUpload = 512 << 10
	longestUpload = 3 * time.Hour
)

func uploadBudget(size int64) time.Duration {
	return min(5*time.Minute+time.Duration(size/slowestUpload)*time.Second, longestUpload)
}

type objectStore interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	UploadPart(context.Context, *s3.UploadPartInput, ...func(*s3.Options)) (*s3.UploadPartOutput, error)
	CompleteMultipartUpload(context.Context, *s3.CompleteMultipartUploadInput, ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(context.Context, *s3.AbortMultipartUploadInput, ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
	HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
}

// uploadArchive stores the archive and confirms the stored size. The SDK sends
// a checksum with every request, which the service checks on arrival.
func uploadArchive(ctx context.Context, store objectStore, bucket, key string, archive io.ReaderAt, size int64, metadata map[string]string) error {
	if size <= singleUploadLimit {
		if _, err := store.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(bucket), Key: aws.String(key), Body: io.NewSectionReader(archive, 0, size),
			ContentLength: aws.Int64(size), ContentType: aws.String("application/octet-stream"), IfNoneMatch: aws.String("*"),
			Metadata: metadata,
		}); err != nil {
			return err
		}
	} else if err := uploadParts(ctx, store, bucket, key, archive, size, metadata); err != nil {
		return err
	}
	stored, err := store.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return fmt.Errorf("confirm the stored archive: %w", err)
	}
	if aws.ToInt64(stored.ContentLength) != size {
		return fmt.Errorf("the stored archive has %d bytes, expected %d", aws.ToInt64(stored.ContentLength), size)
	}
	return nil
}

func uploadParts(ctx context.Context, store objectStore, bucket, key string, archive io.ReaderAt, size int64, metadata map[string]string) (err error) {
	upload, err := store.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(bucket), Key: aws.String(key), ContentType: aws.String("application/octet-stream"), Metadata: metadata,
	})
	if err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		// Unfinished parts cost storage and never appear in a listing.
		abortCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if _, abortErr := store.AbortMultipartUpload(abortCtx, &s3.AbortMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key), UploadId: upload.UploadId}); abortErr != nil {
			err = errors.Join(err, fmt.Errorf("discard the unfinished upload: %w", abortErr))
		}
	}()
	var parts []types.CompletedPart
	for offset := int64(0); offset < size; offset += uploadPartSize {
		length := min(uploadPartSize, size-offset)
		number := aws.Int32(int32(len(parts) + 1)) // #nosec G115 -- a 3 hour upload cannot reach 2^31 parts.
		part, err := store.UploadPart(ctx, &s3.UploadPartInput{
			Bucket: aws.String(bucket), Key: aws.String(key), UploadId: upload.UploadId, PartNumber: number,
			Body: io.NewSectionReader(archive, offset, length), ContentLength: aws.Int64(length),
		})
		if err != nil {
			return fmt.Errorf("upload part %d: %w", *number, err)
		}
		parts = append(parts, types.CompletedPart{
			ETag: part.ETag, PartNumber: number, ChecksumCRC32: part.ChecksumCRC32, ChecksumCRC32C: part.ChecksumCRC32C,
			ChecksumCRC64NVME: part.ChecksumCRC64NVME, ChecksumSHA1: part.ChecksumSHA1, ChecksumSHA256: part.ChecksumSHA256,
		})
	}
	_, err = store.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: aws.String(bucket), Key: aws.String(key), UploadId: upload.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	return err
}
