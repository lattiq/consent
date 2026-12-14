package engine

import (
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/notice"
)

// ExpiryDateLayout is the one value the engine substitutes into a published message: the
// expiry date in the clock's zone; local date formats are the sender's. [design section 10]
const ExpiryDateLayout = "2006-01-02"

// message renders the acknowledgement for a consent event: a message event addressed to
// messages.system in the triggering notice's language, else the principal's, else English.
// Nothing is written when no message system is configured. [design section 14, ADR-0007]
func (e *Engine) message(cur *config.Version, ev consent.Event, lang consent.Language, system string, now time.Time) (consent.Event, bool) {
	tpl, ok := consent.TemplateFor(ev.Type)
	if !ok {
		return consent.Event{}, false
	}
	if ev.Notice != nil {
		lang = ev.Notice.Language
	}
	var expiry time.Time
	if ev.Type == consent.Renewed {
		if p, ok := e.Config.PurposeAt(ev.Purpose, ev.PurposeVersion); ok {
			expiry = p.Validity.End(ev.At)
		}
	}
	return e.messageEvent(cur, tpl, ev.Purpose, lang, system, ev.ID, expiry, now)
}

// messageEvent builds a message event from the published text, filling expiry_date when given.
func (e *Engine) messageEvent(cur *config.Version, tpl string, purpose consent.ID, lang consent.Language, system, ackOf string, expiry, now time.Time) (consent.Event, bool) {
	if cur.Bundle.File.Messages == nil {
		return consent.Event{}, false
	}
	if lang == "" {
		lang = consent.English
	}
	text, lang, ok := cur.Bundle.MessageText(lang, tpl, purpose)
	if !ok {
		return consent.Event{}, false
	}
	if !expiry.IsZero() {
		text = notice.Fill(text, map[string]string{"expiry_date": expiry.Format(ExpiryDateLayout)})
	}
	return consent.Event{
		ID:            newID(now),
		Type:          consent.Message,
		At:            now,
		ConfigVersion: cur.Number,
		System:        system,
		Purpose:       purpose,
		Template:      tpl,
		Language:      lang,
		ToSystem:      cur.Bundle.File.Messages.System,
		Event:         ackOf,
		Text:          text,
	}, true
}
