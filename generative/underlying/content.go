// This file defines the IR (intermediate representation) of the messages exchanged with large language models,
// shared by all the providers and modalities.
//
// CONSTRAINT: define only what is exchanged with the model side here, ie. what a provider adapter sends to a
// model or receives from it. Anything serving another consumer does not belong here, ex: a field only a client
// needs to render a message (such as the signed url of a media). Define it in the layer that owns it, by
// wrapping the IR type, ex: MediaContent in apiserver/domain.

package underlying

import (
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/taichu-lang/raven-agents/tool"
)

type ContentKind string

const (
	ContentKindText  ContentKind = "text"
	ContentKindUsage ContentKind = "usage"

	// ContentKindMedia carries a media payload, either inline bytes or a URI, which depends on the media type.
	// Ex: an image file, a text file, etc.
	ContentKindMedia ContentKind = "media"

	ContentKindToolCall   ContentKind = "tool_call"
	ContentKindToolResult ContentKind = "tool_result"

	// ContentKindReasoning carries the reasoning of a reasoning model. How it reaches the model is left to each
	// provider, as the shape of the request differs between model apis.
	ContentKindReasoning ContentKind = "reasoning"

	// ContentKindSkill discloses a skill to the model. How it reaches the model is left to each provider, as
	// the shape of the request differs between model apis.
	ContentKindSkill ContentKind = "skill"

	// ContentKindToolSearchCall carries a tool search issued by the model. How it reaches the model is left to
	// each provider (ex: OpenAI renders it as a tool_search_call item).
	ContentKindToolSearchCall ContentKind = "tool_search_call"

	// ContentKindToolSearchResult carries the tools a search resolved to. How it reaches the model is left to
	// each provider (ex: OpenAI renders it as a tool_search_output item).
	ContentKindToolSearchResult ContentKind = "tool_search_result"

	// ContentKindSummary carries a compaction summary that replaces the covered messages in the LLM view. How
	// it reaches the model is left to each provider (ex: OpenAI renders it as a user input text with a header),
	// as the wrapping format preferred differs between model families.
	ContentKindSummary ContentKind = "summary"
)

type MediaType string

const (
	MediaTypeImageJPG  MediaType = "image/jpeg"
	MediaTypeImagePNG  MediaType = "image/png"
	MediaTypeImageWebP MediaType = "image/webp"
	MediaTypeImageGIF  MediaType = "image/gif"

	// MediaTypePDF and MediaTypeMarkdown are documents: users attach them to text turns only.
	MediaTypePDF      MediaType = "application/pdf"
	MediaTypeMarkdown MediaType = "text/markdown"
)

func (m MediaType) Image() bool {
	switch m {
	case MediaTypeImageJPG, MediaTypeImagePNG, MediaTypeImageWebP, MediaTypeImageGIF:
		return true
	default:
		return false
	}
}

// MediaKind groups the media types by the input modality of a model that takes them, named as the catalog
// names the modalities (see Modalities): a model with "pdf" input takes the media of kind pdf.
type MediaKind string

const (
	MediaKindImage MediaKind = "image"
	MediaKindPDF   MediaKind = "pdf"
	MediaKindText  MediaKind = "text"
)

// Kind returns the kind of the media type, empty for an unknown type.
func (m MediaType) Kind() MediaKind {
	switch {
	case m.Image():
		return MediaKindImage
	case m == MediaTypePDF:
		return MediaKindPDF
	case m == MediaTypeMarkdown:
		return MediaKindText
	default:
		return ""
	}
}

// Document reports whether the media is a document (pdf or markdown) rather than an image.
func (m MediaType) Document() bool {
	switch m {
	case MediaTypePDF, MediaTypeMarkdown:
		return true
	default:
		return false
	}
}

type MessageContent interface {
	json.Marshaler
	Kind() ContentKind
}

type TextContent struct {
	Text string `json:"text"`
}

func NewTextContent(text string) *TextContent {
	return &TextContent{
		Text: text,
	}
}

func (t TextContent) Kind() ContentKind {
	return ContentKindText
}

func (t *TextContent) MarshalJSON() ([]byte, error) {
	type alias TextContent
	tmp := struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(t),
		Type:  t.Kind(),
	}
	return json.Marshal(tmp)
}

// ModalityUsage is the token usage of one modality, counted the way it is priced: Input, Output, CacheRead and
// CacheWrite have a price each and never overlap, so the cost is the sum of count × price. The adapters convert
// what the providers report into these four, ex: they take the cached tokens out of the input, and add the
// thoughts billed as output to the output. The size of the whole prompt is Input + CacheRead + CacheWrite.
//
// It is embedded in UsageContent, so it must not define MarshalJSON.
type ModalityUsage struct {
	Input      int64 `json:"input,omitzero"`
	Output     int64 `json:"output,omitzero"`
	CacheRead  int64 `json:"cache_read,omitzero"`
	CacheWrite int64 `json:"cache_write,omitzero"`

	// Reasoning is the part of Output spent on reasoning. It is informative and has no price of its own.
	Reasoning int64 `json:"reasoning,omitzero"`
}

type UsageContent struct {
	// ModalityUsage is the text usage, plus whatever the provider does not split by modality, ex: the images a
	// chat model reads.
	ModalityUsage

	// Image is the image usage, not included in the fields above; nil when the provider does not split it.
	Image *ModalityUsage `json:"image,omitzero"`

	// Total is the sum of the four priced counts over all the modalities.
	Total int64 `json:"total,omitzero"`
}

func (u UsageContent) Kind() ContentKind {
	return ContentKindUsage
}

func (u *UsageContent) MarshalJSON() ([]byte, error) {
	type alias UsageContent
	tmp := struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(u),
		Type:  u.Kind(),
	}
	return json.Marshal(tmp)
}

type ToolCallContent struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitzero"`
	Arguments string `json:"arguments"`
}

func NewToolCallContent(id, name, namespace, arguments string) *ToolCallContent {
	return &ToolCallContent{
		ID:        id,
		Name:      name,
		Namespace: namespace,
		Arguments: arguments,
	}
}

func (t ToolCallContent) Kind() ContentKind {
	return ContentKindToolCall
}

func (t *ToolCallContent) MarshalJSON() ([]byte, error) {
	type alias ToolCallContent
	tmp := struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(t),
		Type:  t.Kind(),
	}
	return json.Marshal(tmp)
}

type ToolResultContent struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name,omitzero"`
	Result     string `json:"result"`
	IsError    bool   `json:"is_error,omitzero"`

	// Media holds the media the tool produced, ex: the images of the image generation tool. Result stays the
	// text the model reads; how the media reach the model is left to the media middleware, as most providers
	// only accept text in tool results.
	Media []*MediaContent `json:"media,omitzero"`
}

func NewToolResultContent(toolCallID, name, result string, isError bool) *ToolResultContent {
	return &ToolResultContent{
		ToolCallID: toolCallID,
		Name:       name,
		Result:     result,
		IsError:    isError,
	}
}

func (t ToolResultContent) Kind() ContentKind {
	return ContentKindToolResult
}

func (t *ToolResultContent) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.tagged())
}

// MarshalJSONTo passes the options of the encoder down to Media, so that LogMarshalers reach the nested media.
func (t *ToolResultContent) MarshalJSONTo(enc *jsontext.Encoder) error {
	return jsonv2.MarshalEncode(enc, t.tagged())
}

// LogValue logs the result with the bytes of its media replaced by tags.
func (t *ToolResultContent) LogValue() slog.Value {
	return LogValue(t)
}

func (t *ToolResultContent) tagged() any {
	type alias ToolResultContent
	return struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(t),
		Type:  t.Kind(),
	}
}

// ReasoningContent carries the reasoning produced by a reasoning model. Summary holds the human-readable
// reasoning summary for display (ex: the "thinking" section of the UI, including history replay); providers may
// also round-trip it back as reasoning summary parts. EncryptedContent is the base64-encoded,
// provider-encrypted reasoning payload; it must be preserved and sent back on subsequent turns so the model
// keeps its reasoning context (ex: stateless mode or ZDR).
type ReasoningContent struct {
	ID               string `json:"id,omitzero"`
	Summary          string `json:"summary,omitzero"`
	EncryptedContent string `json:"encrypted_content,omitzero"`
}

func NewReasoningContent(id, summary string) *ReasoningContent {
	return &ReasoningContent{
		ID:      id,
		Summary: summary,
	}
}

// LogValue logs the reasoning with the encrypted payload replaced by a tag.
func (r *ReasoningContent) LogValue() slog.Value {
	return LogValue(r)
}

func (r ReasoningContent) Kind() ContentKind {
	return ContentKindReasoning
}

func (r *ReasoningContent) MarshalJSON() ([]byte, error) {
	type alias ReasoningContent
	tmp := struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(r),
		Type:  r.Kind(),
	}
	return json.Marshal(tmp)
}

// MediaURIScheme prefixes the URI of a media of the media library: raven-file://<media_id>. Messages keep the
// reference only; the bytes are resolved through a MediaStore when the media is sent to a model.
const MediaURIScheme = "raven-file://"

// MediaContent carries one media payload. Exactly one of URI and Data is set: URI points at the media (an
// http(s) url or a media library reference, never a data url), Data holds the raw bytes.
type MediaContent struct {
	MediaType MediaType `json:"media_type"`
	URI       string    `json:"uri,omitzero"`
	Data      []byte    `json:"data,omitzero"`

	// Alt describes the media in text, ex: the prompt of a generated image. It stands in for the media when the
	// media cannot be shown to a model.
	Alt string `json:"alt,omitzero"`

	// Name is the file name of an uploaded media, ex: the name of an attached document.
	Name string `json:"name,omitzero"`

	// Metadata tells how the model uses an input media; nil for a plain input, ex: an image to read, edit or
	// take as a reference.
	Metadata *MediaMetadata `json:"metadata,omitzero"`
}

// MediaReferenceType is the use of an input media other than a plain input.
type MediaReferenceType string

// MediaReferenceMask marks the mask of an image edit: it applies to the first source image.
const MediaReferenceMask MediaReferenceType = "mask"

// MediaMetadata describes how the model uses an input media.
type MediaMetadata struct {
	ReferenceType MediaReferenceType `json:"reference_type,omitzero"`
}

// IsMask reports whether the media is the mask of an image edit.
func (m *MediaContent) IsMask() bool {
	return m.Metadata != nil && m.Metadata.ReferenceType == MediaReferenceMask
}

// NewMediaReference references the media id of the media library.
func NewMediaReference(id string, media MediaType, alt string) *MediaContent {
	return &MediaContent{
		MediaType: media,
		URI:       MediaURIScheme + id,
		Alt:       alt,
	}
}

// WithName sets the file name of the media and returns it.
func (m *MediaContent) WithName(name string) *MediaContent {
	m.Name = name
	return m
}

// MediaID returns the media library id the content references, if it is a reference.
func (m *MediaContent) MediaID() (string, bool) {
	return strings.CutPrefix(m.URI, MediaURIScheme)
}

func NewMediaContentFromURI(media MediaType, uri string) *MediaContent {
	return &MediaContent{
		MediaType: media,
		URI:       uri,
	}
}

func NewMediaContentFromData(media MediaType, data []byte) *MediaContent {
	return &MediaContent{
		MediaType: media,
		Data:      data,
	}
}

func (m MediaContent) Kind() ContentKind {
	return ContentKindMedia
}

func (m *MediaContent) MarshalJSON() ([]byte, error) {
	type alias MediaContent
	tmp := struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(m),
		Type:  m.Kind(),
	}
	return json.Marshal(tmp)
}

// LogValue logs the media with its bytes replaced by a tag.
func (m *MediaContent) LogValue() slog.Value {
	return LogValue(m)
}

func (s *MediaContent) Validate() error {
	switch {
	case len(s.Data) > 0 && s.URI != "":
		return errors.New("media content: data and uri are mutually exclusive")
	case len(s.Data) == 0 && s.URI == "":
		return errors.New("media content: one of data or uri is required")
	case s.URI != "" && !validMediaURI(s.URI):
		// The uri is left out of the error, as a data url would carry the whole payload.
		return errors.New("media content: uri must be an http(s) url or a media library reference")
	}

	return nil
}

func validMediaURI(uri string) bool {
	if id, ok := strings.CutPrefix(uri, MediaURIScheme); ok {
		return id != ""
	}

	parsed, err := url.Parse(uri)
	return err == nil && parsed.Host != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

// ImageURI returns the url a provider can read the image from: the uri, or a data url of the bytes. A media
// library reference has no such url until it is resolved, so it yields an empty string.
func (s *MediaContent) ImageURI() string {
	if !s.MediaType.Image() {
		return ""
	}

	if _, ok := s.MediaID(); ok {
		return ""
	}

	if s.URI != "" {
		return s.URI
	}

	encoded := base64.StdEncoding.EncodeToString(s.Data)
	return fmt.Sprintf("data:%s;base64,%s", s.MediaType, encoded)
}

// TODO(Leo): Move to agent, as llm does not render SkillContent.
//
// SkillContent marks one skill the caller selected for the turn that carries it. It is a selection
// marker only: before the turn starts, the agent resolves it into a Skill tool call and its tool
// result (see beforeUserInput), so no provider adapter ever renders this content.
type SkillContent struct {
	Name        string `json:"name"`
	Description string `json:"description,omitzero"`
}

func (s SkillContent) Kind() ContentKind {
	return ContentKindSkill
}

func (s *SkillContent) MarshalJSON() ([]byte, error) {
	type alias SkillContent
	tmp := struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(s),
		Type:  s.Kind(),
	}
	return json.Marshal(tmp)
}

func NewUnresolvedSkillContent(name string) *SkillContent {
	return &SkillContent{
		Name: name,
	}
}

// ToolSearchCallContent is a search the model issued, living in an assistant message. Arguments is kept raw:
// the agent parses query/limit against the schema it advertised, so a schema change never touches the message
// layer or the persisted format.
type ToolSearchCallContent struct {
	ID        string          `json:"id,omitzero"`
	CallID    string          `json:"call_id"`
	Arguments json.RawMessage `json:"arguments"`
}

func NewToolSearchCallContent(id, callID string, arguments json.RawMessage) *ToolSearchCallContent {
	return &ToolSearchCallContent{
		ID:        id,
		CallID:    callID,
		Arguments: arguments,
	}
}

func (t ToolSearchCallContent) Kind() ContentKind {
	return ContentKindToolSearchCall
}

func (t *ToolSearchCallContent) MarshalJSON() ([]byte, error) {
	type alias ToolSearchCallContent
	tmp := struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(t),
		Type:  t.Kind(),
	}
	return json.Marshal(tmp)
}

// ToolDefinition is the serializable definition of a tool carried by a tool search result, so the model sees
// the full shape (name, description, input schema) of a discovered tool.
type ToolDefinition struct {
	Name string `json:"name"`
	// Namespace is required for OpenAI.
	Namespace   string             `json:"namespace,omitzero"`
	Description string             `json:"description,omitzero"`
	InputSchema *jsonschema.Schema `json:"input_schema,omitzero"`
}

// Tools are the tools declared to a model. They are encoded as ToolDefinition: the model only needs the name,
// the description and the input schema. The decoded ones carry these too and cannot be called.
type Tools []tool.SchemaTool

func (t Tools) MarshalJSON() ([]byte, error) {
	definitions := make([]*ToolDefinition, 0, len(t))
	for _, declared := range t {
		if declared == nil {
			return nil, errors.New("marshal tools: null tool")
		}

		definitions = append(definitions, &ToolDefinition{
			Name:        declared.Name(),
			Description: declared.Description(),
			InputSchema: declared.InSchema(),
		})
	}

	return json.Marshal(definitions)
}

func (t *Tools) UnmarshalJSON(data []byte) error {
	var definitions []ToolDefinition
	if err := json.Unmarshal(data, &definitions); err != nil {
		return fmt.Errorf("unmarshal tools: %w", err)
	}

	tools := make(Tools, 0, len(definitions))
	for _, definition := range definitions {
		tools = append(tools, &declaredTool{definition: definition})
	}

	*t = tools
	return nil
}

// declaredTool is a tool decoded from its definition.
type declaredTool struct {
	definition ToolDefinition
}

var _ tool.SchemaTool = (*declaredTool)(nil)

func (d *declaredTool) Name() string {
	return d.definition.Name
}

func (d *declaredTool) Description() string {
	return d.definition.Description
}

func (d *declaredTool) InSchema() *jsonschema.Schema {
	return d.definition.InputSchema
}

// OutSchema is always nil, as the definition does not carry it.
func (d *declaredTool) OutSchema() *jsonschema.Schema {
	return nil
}

// ToolSearchResultContent is the result of a tool search, living in a RoleTool message next to
// ToolResultContent. It carries the full definitions of the tools the search resolved to.
type ToolSearchResultContent struct {
	CallID string            `json:"call_id"`
	Tools  []*ToolDefinition `json:"tools"`
}

func NewToolSearchResultContent(callID string, tools []*ToolDefinition) *ToolSearchResultContent {
	return &ToolSearchResultContent{
		CallID: callID,
		Tools:  tools,
	}
}

func (t ToolSearchResultContent) Kind() ContentKind {
	return ContentKindToolSearchResult
}

func (t *ToolSearchResultContent) MarshalJSON() ([]byte, error) {
	type alias ToolSearchResultContent
	tmp := struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(t),
		Type:  t.Kind(),
	}
	return json.Marshal(tmp)
}

// SummaryContent carries the compaction summary that replaces the covered messages in the LLM view. It only
// holds the text the model reads.
type SummaryContent struct {
	Text string `json:"text"`
}

func NewSummaryContent(text string) *SummaryContent {
	return &SummaryContent{
		Text: text,
	}
}

func (s SummaryContent) Kind() ContentKind {
	return ContentKindSummary
}

func (s *SummaryContent) MarshalJSON() ([]byte, error) {
	type alias SummaryContent
	tmp := struct {
		*alias
		Type ContentKind `json:"type"`
	}{
		alias: (*alias)(s),
		Type:  s.Kind(),
	}
	return json.Marshal(tmp)
}

// UnmarshalMessageContents decodes the JSON produced by marshalling a MessageContents. It is the inverse of the
// per type MarshalJSON methods: every content carries the type discriminator they write next to their own
// fields.
func UnmarshalMessageContents(data []byte) (MessageContents, error) {
	if len(data) == 0 {
		return MessageContents{}, nil
	}

	var items []json.RawMessage
	if err := json.Unmarshal(data, &items); err != nil {
		return nil, fmt.Errorf("unmarshal message contents: %w", err)
	}

	contents := make(MessageContents, 0, len(items))
	for _, item := range items {
		content, err := unmarshalMessageContent(item)
		if err != nil {
			return nil, err
		}

		contents = append(contents, content)
	}

	return contents, nil
}

// UnmarshalJSON decodes the contents by their type discriminator, see UnmarshalMessageContents. It lets a
// struct holding a message be decoded as a whole, as encoding/json cannot pick the types of the elements.
func (c *MessageContents) UnmarshalJSON(data []byte) error {
	contents, err := UnmarshalMessageContents(data)
	if err != nil {
		return err
	}

	*c = contents
	return nil
}

func unmarshalMessageContent(data json.RawMessage) (MessageContent, error) {
	var discriminator struct {
		Type ContentKind `json:"type"`
	}
	if err := json.Unmarshal(data, &discriminator); err != nil {
		return nil, fmt.Errorf("unmarshal message content: %w", err)
	}

	var content MessageContent
	switch discriminator.Type {
	case ContentKindText:
		content = new(TextContent)
	case ContentKindUsage:
		content = new(UsageContent)
	case ContentKindMedia:
		content = new(MediaContent)
	case ContentKindToolCall:
		content = new(ToolCallContent)
	case ContentKindToolResult:
		content = new(ToolResultContent)
	case ContentKindReasoning:
		content = new(ReasoningContent)
	case ContentKindSkill:
		content = new(SkillContent)
	case ContentKindToolSearchCall:
		content = new(ToolSearchCallContent)
	case ContentKindToolSearchResult:
		content = new(ToolSearchResultContent)
	case ContentKindSummary:
		content = new(SummaryContent)
	default:
		return nil, fmt.Errorf("unmarshal message content: unknown type %q", discriminator.Type)
	}

	if err := json.Unmarshal(data, content); err != nil {
		return nil, fmt.Errorf("unmarshal %s content: %w", discriminator.Type, err)
	}

	return content, nil
}

const (
	// LogTagImageBase64 stands in for base64 image data in logs.
	LogTagImageBase64 = "<image_base64>"
	// LogTagBase64 stands in for base64 data of a non-image media in logs.
	LogTagBase64 = "<base64>"
	// LogTagEncryptedThinking stands in for the encrypted reasoning payload in logs.
	LogTagEncryptedThinking = "<encrypted_thinking>"
)

func base64LogTag(media MediaType) string {
	if strings.HasPrefix(string(media), "image/") {
		return LogTagImageBase64
	}

	return LogTagBase64
}

// RedactDataURL replaces the payload of a base64 data URL with a tag for logging, ex:
// data:image/png;base64,<image_base64>. Any other uri is returned as is.
func RedactDataURL(uri string) string {
	header, _, ok := strings.Cut(uri, ";base64,")
	media, isDataURL := strings.CutPrefix(header, "data:")
	if !ok || !isDataURL {
		return uri
	}

	return header + ";base64," + base64LogTag(MediaType(media))
}

// LogMarshalers replace the bulky payloads of message contents (base64 media, encrypted reasoning) with tags
// when marshaling for logs; the persisted and wire formats are untouched. A new content type carrying such a
// payload adds its marshaler here. A type that nests contents in a custom MarshalJSON must also implement
// MarshalJSONTo with jsonv2.MarshalEncode, otherwise the marshalers stop at it (see ToolResultContent). Each
// marshaler encodes a local alias type: encoding the type itself would invoke the same marshaler and recurse.
var LogMarshalers = jsonv2.JoinMarshalers(
	jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, m *MediaContent) error {
		type alias MediaContent
		redacted := struct {
			*alias
			URI  string      `json:"uri,omitzero"`
			Data string      `json:"data,omitzero"`
			Type ContentKind `json:"type"`
		}{
			alias: (*alias)(m),
			URI:   RedactDataURL(m.URI),
			Type:  m.Kind(),
		}
		if len(m.Data) > 0 {
			redacted.Data = base64LogTag(m.MediaType)
		}
		return jsonv2.MarshalEncode(enc, redacted)
	}),
	jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, r *ReasoningContent) error {
		type alias ReasoningContent
		redacted := struct {
			*alias
			EncryptedContent string      `json:"encrypted_content,omitzero"`
			Type             ContentKind `json:"type"`
		}{
			alias: (*alias)(r),
			Type:  r.Kind(),
		}
		if r.EncryptedContent != "" {
			redacted.EncryptedContent = LogTagEncryptedThinking
		}
		return jsonv2.MarshalEncode(enc, redacted)
	}),
)

// LogValue marshals value for a log record with LogMarshalers and the given extra marshalers, so the record
// carries it as nested JSON without bulky payloads. It is meant for the LogValue method of slog.LogValuer.
//
// slog only calls the LogValue method of the logged value itself, never of the values nested in it. So every
// struct that reaches message contents and is passed to a logger needs its own method, and a bare slice such as
// []*Message must be wrapped with this function at the log call.
func LogValue(value any, marshalers ...*jsonv2.Marshalers) slog.Value {
	body, err := jsonv2.Marshal(
		value,
		jsonv2.WithMarshalers(
			jsonv2.JoinMarshalers(append([]*jsonv2.Marshalers{LogMarshalers}, marshalers...)...),
		),
		jsontext.AllowInvalidUTF8(true),
	)
	if err != nil {
		return slog.StringValue("!ERROR:" + err.Error())
	}

	return slog.AnyValue(json.RawMessage(body))
}
