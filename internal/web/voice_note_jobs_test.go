package web

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"

	"kredit/internal/config"
	"kredit/internal/db"
	"kredit/internal/jobs"
	"kredit/internal/whatsapp"
)

type failingVoiceSource struct{ calls int }

func (s *failingVoiceSource) DownloadMedia(context.Context, string) ([]byte, string, error) {
	s.calls++
	return nil, "", errors.New("media download failed")
}

func TestQueuedVoiceNoteIsAnsweredOnceWithTheAssistantOff(t *testing.T) {
	provider := &trackedReplyProvider{saved: map[string]bool{}}
	server := auditMetaMessageServer(&provider.auditMetaReplyProvider)
	server.runtime.Notifications.RegisterProvider(provider)
	sealed, err := server.runtime.Notifications.SealDestination("2348000000000")
	if err != nil {
		t.Fatal(err)
	}
	args := jobs.VoiceNoteArgs{MessageID: "voice-1", MediaID: "321", PhoneID: "123", Sender: sealed}
	// The runtime has no assistant, as when its flag is off. Reaching the
	// provider or the model would need one.
	for range 2 {
		if err = server.runtime.HandleVoiceNote(t.Context(), config.Config{}, args, false); err != nil {
			t.Fatal(err)
		}
	}
	if provider.calls != 1 {
		t.Fatalf("one voice note was answered %d times", provider.calls)
	}
	args.MessageID, args.Sender = "voice-2", []byte("unreadable")
	if err = server.runtime.HandleVoiceNote(t.Context(), config.Config{}, args, true); err == nil || provider.calls != 1 {
		t.Fatalf("a voice note without a readable sender was answered: %v", err)
	}
}

func TestUnreadableVoiceNoteAsksForAnotherAttemptAndKeepsAReply(t *testing.T) {
	source := &failingVoiceSource{}
	reply, err := (&Runtime{WhatsAppAI: whatsapp.NewAIParser("synthetic-key")}).readVoiceNote(t.Context(), source, "321", "https://kredit.ng")
	if err == nil || source.calls != 1 || !strings.Contains(reply, "send") {
		t.Fatalf("reply=%q calls=%d err=%v", reply, source.calls, err)
	}
}

func TestVoiceNoteWebhookOnlyQueuesPrivateWork(t *testing.T) {
	if os.Getenv("KREDIT_INTEGRATION") != "1" || os.Getenv("APP_DATABASE_URL") == "" {
		t.Skip("integration database required")
	}
	database, err := db.OpenAsRole(t.Context(), os.Getenv("APP_DATABASE_URL"), "kredit_app")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	provider := &auditMetaReplyProvider{}
	server := auditMetaMessageServer(provider)
	server.runtime.WhatsAppAI = whatsapp.NewAIParser("synthetic-key")
	if server.runtime.WebhookJobs, err = jobs.NewEnqueueClient(database.Raw()); err != nil {
		t.Fatal(err)
	}
	id := "voice-" + uuid.NewString()
	defer func() {
		_, _ = database.Raw().Exec(context.Background(), `DELETE FROM jobs.river_job WHERE args->>'message_id'=$1`, id)
	}()
	message := map[string]any{"id": id, "from": "2348012345678", "type": "audio", "audio": map[string]string{"id": "321"}}
	for range 2 {
		if response := auditMetaMessageRequest(t, server, message); response.Code != 200 {
			t.Fatalf("status=%d %s", response.Code, response.Body)
		}
	}
	var queued int
	var args string
	if err = database.Raw().QueryRow(t.Context(), `SELECT count(*),min(args::text) FROM jobs.river_job WHERE kind=$1 AND args->>'message_id'=$2`, jobs.KindVoiceNote, id).Scan(&queued, &args); err != nil {
		t.Fatal(err)
	}
	if queued != 1 || provider.calls != 0 || strings.Contains(args, "2348012345678") {
		t.Fatalf("queued=%d replies=%d args=%s", queued, provider.calls, args)
	}
}
