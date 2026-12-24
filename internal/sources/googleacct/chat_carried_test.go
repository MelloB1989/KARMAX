package googleacct

import (
	"encoding/json"
	"testing"

	"github.com/MelloB1989/karmax/internal/sources/gchat"
)

// A message as the Chat API documents it, made up: the words outside text are
// read into the message, and text stays what it was.
func TestAChatMessageKeepsWhatItCarriesBesideText(t *testing.T) {
	raw := `{
	  "name": "spaces/AAA/messages/m2", "text": "", "argumentText": "",
	  "formattedText": "*ship it*",
	  "createTime": "2026-11-02T09:00:00Z",
	  "sender": {"name": "users/300", "displayName": "Rahul Verma", "type": "HUMAN"},
	  "cardsV2": [{"cardId": "c1", "card": {"header": {"title": "Release 4.2", "subtitle": "staging"},
	    "sections": [{"header": "Checks", "widgets": [
	      {"textParagraph": {"text": "All tests passed"}},
	      {"decoratedText": {"topLabel": "Owner", "text": "Meera"}}]}]}}],
	  "cards": [{"header": {"title": "Old card"}, "sections": [{"widgets": [{"keyValue": {"topLabel": "Ticket", "content": "OPS-9"}}]}]}],
	  "attachment": [{"name": "spaces/AAA/messages/m2/attachments/x", "contentName": "plan.pdf", "contentType": "application/pdf",
	    "downloadUri": "https://chat.example.com/download?token=SECRET", "attachmentDataRef": {"resourceName": "TOKENLIKE"}}],
	  "quotedMessageMetadata": {"name": "spaces/AAA/messages/m1", "lastUpdateTime": "2026-11-02T08:59:00Z",
	    "quotedMessageSnapshot": {"sender": "users/400", "text": "can we ship tonight?"}}
	}`
	var m apiMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	got := m.toMessage("spaces/AAA")
	if got.Text != "" {
		t.Errorf("text became %q", got.Text)
	}
	if got.FormattedText != "*ship it*" {
		t.Errorf("formatted text %q", got.FormattedText)
	}
	if want := "Old card\nTicket\nOPS-9\nRelease 4.2\nstaging\nChecks\nAll tests passed\nOwner\nMeera"; got.CardText != want {
		t.Errorf("card text %q, want %q", got.CardText, want)
	}
	if len(got.Attachments) != 1 || got.Attachments[0] != (gchat.Attachment{Name: "plan.pdf", Type: "application/pdf"}) {
		t.Errorf("attachments %+v: want name and type only", got.Attachments)
	}
	if got.QuotedMessage != "spaces/AAA/messages/m1" || got.QuotedText != "can we ship tonight?" || got.QuotedAuthor != "users/400" {
		t.Errorf("quote %q %q %q", got.QuotedMessage, got.QuotedText, got.QuotedAuthor)
	}
}
