package web

import (
	"context"
	"errors"
	"strings"

	"kredit/internal/config"
	"kredit/internal/jobs"
	"kredit/internal/notifications"

	"github.com/riverqueue/river"
)

type voiceDownloader interface {
	DownloadMedia(context.Context, string) ([]byte, string, error)
}

func voiceNotesOffReply(appURL string) string {
	return "We cannot read voice notes right now. Send the goods, the amount and the payment day as a message, or record the sale in Kredit: " + appURL + "/workspace/give"
}

func (s *Server) queueVoiceNote(ctx context.Context, messageID, mediaID, phoneID, sender string) error {
	// Job arguments stay readable to operators, so the phone number is sealed.
	sealed, err := s.runtime.Notifications.SealDestination(sender)
	if err != nil {
		return err
	}
	return s.runtime.WebhookJobs.EnqueueVoiceNote(context.WithoutCancel(ctx), jobs.VoiceNoteArgs{MessageID: messageID, MediaID: mediaID, PhoneID: phoneID, Sender: sealed})
}

// readVoiceNote returns the answer to a voice note. The error says that another
// attempt may do better; the reply is still what to send if there is none.
func (r *Runtime) readVoiceNote(ctx context.Context, source voiceDownloader, mediaID, appURL string) (string, error) {
	audio, mime, err := source.DownloadMedia(ctx, mediaID)
	if err != nil {
		return "Sorry, we could not retrieve that voice note. Please try sending it again.", err
	}
	result, err := r.WhatsAppAI.ParseAudio(ctx, audio, mime)
	return assistantReply(result, err, appURL), err
}

// HandleVoiceNote downloads, reads and answers one voice note. The recording and
// its text exist only in memory while this runs.
func (r *Runtime) HandleVoiceNote(ctx context.Context, cfg config.Config, args jobs.VoiceNoteArgs, lastAttempt bool) error {
	if r.Notifications == nil {
		return errors.New("WhatsApp replies are unavailable")
	}
	answered, err := r.Notifications.WhatsAppReplySubmitted(ctx, args.MessageID)
	if err != nil {
		return err
	}
	if answered {
		return nil
	}
	sender, err := r.Notifications.OpenDestination(args.Sender)
	if err != nil {
		return river.JobCancel(errors.New("voice note sender cannot be read"))
	}
	appURL := strings.TrimRight(cfg.AppBaseURL, "/")
	reply := voiceNotesOffReply(appURL)
	// The assistant may have been switched off since the note was queued.
	if r.WhatsAppAI.Enabled() {
		connector, connectorErr := notifications.ResolveConnector(ctx, r.PlatformSettings, notifications.ChannelWhatsApp)
		if connectorErr != nil {
			return connectorErr
		}
		if connector == nil || !connector.Enabled || connector.Adapter != "meta" {
			return river.JobCancel(errors.New("WhatsApp is switched off"))
		}
		provider, providerErr := notifications.NewMetaProvider(*connector)
		if providerErr != nil || provider.PhoneID() != args.PhoneID {
			return river.JobCancel(errors.New("the voice note was sent to another WhatsApp number"))
		}
		if reply, err = r.readVoiceNote(ctx, provider, args.MediaID, appURL); err != nil && !lastAttempt {
			return err
		}
	}
	// A reply that may already have gone out is never sent twice.
	if err = r.Notifications.SendWhatsAppReply(ctx, args.MessageID, sender, reply); err != nil && !notifications.ReplyFinished(err) {
		return err
	}
	return nil
}
