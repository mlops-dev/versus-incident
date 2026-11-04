package jira

import (
	"encoding/json"
	"strings"
)

// The response types decode only the fields the tools surface. Jira returns a
// much larger object; unmodeled fields are ignored by encoding/json.

type issueResponse struct {
	Key    string       `json:"key"`
	Fields issueFieldsT `json:"fields"`
}

type issueFieldsT struct {
	Summary     string          `json:"summary"`
	Description json.RawMessage `json:"description"` // ADF document
	Status      statusT         `json:"status"`
	Created     string          `json:"created"`
	Updated     string          `json:"updated"`
	Reporter    userT           `json:"reporter"`
	Comment     commentPage     `json:"comment"`
	Attachment  []attachmentT   `json:"attachment"`
}

type statusT struct {
	Name string `json:"name"`
}

type userT struct {
	DisplayName string `json:"displayName"`
}

type commentPage struct {
	Comments []commentT `json:"comments"`
}

type commentT struct {
	Author  userT           `json:"author"`
	Created string          `json:"created"`
	Body    json.RawMessage `json:"body"` // ADF document
}

type attachmentT struct {
	Filename string `json:"filename"`
	MimeType string `json:"mimeType"`
	Content  string `json:"content"` // authenticated download URL
	Size     int64  `json:"size"`
}

// searchResponse is the paged result of a JQL search. Hits carry only the
// lightweight fields requested; detail is fetched per issue.
type searchResponse struct {
	Total  int `json:"total"`
	Issues []struct {
		Key    string `json:"key"`
		Fields struct {
			Summary string  `json:"summary"`
			Status  statusT `json:"status"`
			Updated string  `json:"updated"`
		} `json:"fields"`
	} `json:"issues"`
}

// ImageRef is a reference to one image attachment: enough for the model to know
// an image exists and for a later step to download its bytes. The bytes are not
// fetched here; downloading them and attaching them to the analysis input is
// deferred to the snapshot-building step, which runs before analysis and can
// carry images to a multimodal model.
type ImageRef struct {
	Filename string `json:"filename"`
	MIME     string `json:"mime"`
	URL      string `json:"url"`
	Size     int64  `json:"size"`
}

// normalizeIssue flattens the decoded Jira issue into the JSON-marshalable map
// the tool returns. ADF bodies become plain text, comments are bounded to the
// most recent `maxComments`, and image attachments are surfaced as references.
// Free-text fields pass through the scrubber on the way out because a
// description or comment can carry sensitive operational detail.
func normalizeIssue(resp issueResponse, key string, maxComments int, s scrubber) map[string]any {
	f := resp.Fields

	comments := f.Comment.Comments
	// Keep the most recent comments: Jira returns them oldest-first, so the
	// tail is the newest activity, which is the most relevant to a live
	// incident.
	if len(comments) > maxComments {
		comments = comments[len(comments)-maxComments:]
	}
	outComments := make([]map[string]any, 0, len(comments))
	for _, c := range comments {
		outComments = append(outComments, map[string]any{
			"author":  c.Author.DisplayName,
			"created": c.Created,
			"body":    scrub(s, ADFToText(c.Body)),
		})
	}

	images := make([]ImageRef, 0)
	for _, a := range f.Attachment {
		if !strings.HasPrefix(strings.ToLower(a.MimeType), "image/") {
			continue
		}
		images = append(images, ImageRef{
			Filename: a.Filename,
			MIME:     a.MimeType,
			URL:      a.Content,
			Size:     a.Size,
		})
	}

	return map[string]any{
		"key":               key,
		"summary":           scrub(s, f.Summary),
		"description_text":  scrub(s, ADFToText(f.Description)),
		"status":            f.Status.Name,
		"created":           f.Created,
		"updated":           f.Updated,
		"reporter":          f.Reporter.DisplayName,
		"comments":          outComments,
		"image_attachments": images,
	}
}
