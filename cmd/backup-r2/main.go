package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"filippo.io/age"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func main() {
	var directory string
	var keepDays int
	flag.StringVar(&directory, "local-dir", "/home/kredit/backups", "Private local backup directory (0700)")
	flag.IntVar(&keepDays, "keep-days", 14, "Days to retain local backups after successful replication")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := runBackup(ctx, directory, keepDays)
	stop()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Backup failed: %v\n", err)
		os.Exit(1)
	}
}

func runBackup(ctx context.Context, directory string, keepDays int) (err error) {
	if keepDays <= 0 || keepDays > 36500 {
		return errors.New("keep-days must be between 1 and 36500")
	}
	endpoint, bucket := os.Getenv("OBJECT_STORAGE_ENDPOINT"), os.Getenv("OBJECT_STORAGE_BUCKET")
	accessKey, secretKey := os.Getenv("OBJECT_STORAGE_ACCESS_KEY"), os.Getenv("OBJECT_STORAGE_SECRET_KEY")
	if err = validateBackupDestination(endpoint); err != nil {
		return err
	}
	for _, value := range []string{bucket, accessKey, secretKey} {
		if strings.TrimSpace(value) == "" || strings.Contains(value, "<") || strings.HasPrefix(value, "your-") {
			return errors.New("complete non-placeholder R2 bucket and credentials are required")
		}
	}
	// Both kinds of age key are accepted, because many servers still ship an age
	// that cannot make post-quantum ones ("age-keygen -pq").
	recipients, err := age.ParseRecipients(strings.NewReader(os.Getenv("BACKUP_AGE_RECIPIENT"))) //nolint:staticcheck // See above.
	if err != nil || len(recipients) != 1 {
		return errors.New("BACKUP_AGE_RECIPIENT must be the age public key whose private key is kept off this server")
	}
	container := envDefault("BACKUP_POSTGRES_CONTAINER", "kredit-prod-postgres-1")
	user := envDefault("BACKUP_POSTGRES_USER", "kredit")
	database := envDefault("BACKUP_POSTGRES_DB", "kredit")
	if !backupContainer.MatchString(container) || !backupDatabaseIdentifier.MatchString(user) || !backupDatabaseIdentifier.MatchString(database) {
		return errors.New("invalid PostgreSQL container, database or user identifier")
	}
	root, err := openBackupRoot(directory)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	now := time.Now().UTC()
	timestamp := now.Format("20060102T150405Z")
	name := "kredit-" + timestamp + ".dump.gz.age"
	dumpCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	archive, err := captureArchive(root, name, recipients[0], func(writer io.Writer) error {
		// Fixed executable and argument positions; identifiers are restricted above.
		// No shell, free-form flags or connection strings are accepted.
		dump := exec.CommandContext(dumpCtx, "docker", "exec", container, "pg_dump", "-U", user, "-d", database, "--format=custom") // #nosec G204 G702 -- validated identifiers; fixed docker/pg_dump argument vector, no shell.
		dump.WaitDelay = 5 * time.Second
		dump.Stderr = os.Stderr
		verify := exec.CommandContext(dumpCtx, "docker", "exec", "-i", container, "pg_restore", "--file=/dev/null") // #nosec G204 G702 -- validated container name; fixed argument vector, no shell.
		verify.WaitDelay = 5 * time.Second
		verify.Stderr = os.Stderr
		return dumpVerified(dump, verify, writer)
	})
	if err != nil {
		return fmt.Errorf("capture database dump: %w", err)
	}
	defer func() { err = errors.Join(err, archive.file.Close()) }()
	fmt.Printf("[%s] Local backup captured: %s (%d bytes, sha256: %s)\n", timestamp, name, archive.size, archive.checksum)

	uploadCtx, cancelUpload := context.WithTimeout(ctx, uploadBudget(archive.size))
	defer cancelUpload()
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	config, err := awsconfig.LoadDefaultConfig(uploadCtx,
		awsconfig.WithHTTPClient(client), awsconfig.WithRegion(envDefault("OBJECT_STORAGE_REGION", "auto")),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(accessKey, secretKey, "")))
	// The SDK's errors carry the operation, status and request ID, never the
	// credentials, so they are kept: without them a failed upload is undiagnosable.
	if err != nil {
		return fmt.Errorf("R2 configuration failed; local backup retained: %w", err)
	}
	store := s3.NewFromConfig(config, func(o *s3.Options) { o.BaseEndpoint = aws.String(endpoint); o.UsePathStyle = true })
	key := "database-backups/" + name
	if err = uploadArchive(uploadCtx, store, bucket, key, archive.file, archive.size, map[string]string{"sha256": archive.checksum, "created-at": timestamp, "environment": "production"}); err != nil {
		return fmt.Errorf("R2 archive replication failed; local backup retained and retention skipped: %w", err)
	}
	if _, err = store.PutObject(uploadCtx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key + ".sha256"), Body: strings.NewReader(archive.sidecar()),
		ContentType: aws.String("text/plain"), IfNoneMatch: aws.String("*"),
	}); err != nil {
		return fmt.Errorf("R2 checksum replication failed; local backup retained and retention skipped: %w", err)
	}
	// Recorded only once both objects are stored: this is what the alert reads.
	recordCtx, cancelRecord := context.WithTimeout(ctx, time.Minute)
	defer cancelRecord()
	record := exec.CommandContext(recordCtx, "docker", "exec", container, "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-U", user, "-d", database, "-c", backupEvidence(name, archive)) // #nosec G204 G702 -- validated identifiers, generated name and hex checksum; no shell.
	record.Stdout, record.Stderr = os.Stdout, os.Stderr
	if err = record.Run(); err != nil {
		return fmt.Errorf("backup stored in R2 but its success was not recorded: %w", err)
	}
	if err = pruneBackups(root, now.AddDate(0, 0, -keepDays)); err != nil {
		return err
	}
	fmt.Printf("[%s] Backup replication and retention completed.\n", timestamp)
	return nil
}
