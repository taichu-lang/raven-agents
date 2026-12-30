package application

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // registers the decoder used to read the dimensions of uploads
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/taichu-lang/raven-agents/apiserver/configs"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/apiserver/infrastructure"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/blob"
	"github.com/taichu-lang/raven-agents/pkg/database"
)

var (
	ErrMediaTooLarge    = errors.New("media is too large")
	ErrMediaUnsupported = errors.New("unsupported media type, use png, jpeg, webp, pdf or markdown")

	// ErrMediaURLInvalid is returned for a content url whose signature is wrong or expired.
	ErrMediaURLInvalid = errors.New("invalid or expired media url")
)

// mediaURLTTL is how long a signed media url stays valid.
const mediaURLTTL = time.Hour

var supportedMediaTypes = map[string]underlying.MediaType{
	"image/png":       underlying.MediaTypeImagePNG,
	"image/jpeg":      underlying.MediaTypeImageJPG,
	"image/webp":      underlying.MediaTypeImageWebP,
	"application/pdf": underlying.MediaTypePDF,
}

// libraryMediaTypes are the media types the library holds.
var libraryMediaTypes = []underlying.MediaType{
	underlying.MediaTypeImagePNG,
	underlying.MediaTypeImageJPG,
	underlying.MediaTypeImageWebP,
	underlying.MediaTypePDF,
	underlying.MediaTypeMarkdown,
}

// mediaTypesOfKinds returns the media types of the comma separated kinds, ex: "image,pdf"; none filters
// nothing.
func mediaTypesOfKinds(kinds string) ([]string, error) {
	mediaTypes := make([]string, 0)
	for kind := range strings.SplitSeq(kinds, ",") {
		kind = strings.TrimSpace(kind)
		if kind == "" {
			continue
		}

		found := false
		for _, mediaType := range libraryMediaTypes {
			if string(mediaType.Kind()) == kind {
				mediaTypes = append(mediaTypes, string(mediaType))
				found = true
			}
		}

		if !found {
			return nil, fmt.Errorf("unknown media kind %q", kind)
		}
	}

	return mediaTypes, nil
}

// maxMediaNameLength bounds the stored file name, as the name column does.
const maxMediaNameLength = 255

// detectMediaType sniffs the media type from the bytes rather than trusting the client. Markdown has no magic
// bytes: it is accepted as utf-8 text whose file name has a markdown extension.
func detectMediaType(data []byte, name string) (underlying.MediaType, bool) {
	sniffed := http.DetectContentType(data)
	if mediaType, ok := supportedMediaTypes[sniffed]; ok {
		return mediaType, true
	}

	extension := strings.ToLower(filepath.Ext(name))
	if strings.HasPrefix(sniffed, "text/plain") && (extension == ".md" || extension == ".markdown") &&
		utf8.Valid(data) {
		return underlying.MediaTypeMarkdown, true
	}

	return "", false
}

// sanitizeMediaName keeps the base name of an uploaded file, within the length of the name column.
func sanitizeMediaName(name string) string {
	name = strings.TrimSpace(filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	if name == "." || name == "/" {
		return ""
	}

	// Trim whole runes, so a multi-byte character is never cut.
	for len(name) > maxMediaNameLength {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}

	return name
}

// MediaService owns the media library: the bytes live in the object store, the records in the media table.
// Every access is scoped to the owner, except the content route, which a signed url authorizes.
type MediaService struct {
	store      *infrastructure.MediaStore
	objects    blob.ObjectStore
	signingKey []byte
	maxUpload  int64
	logger     *slog.Logger
}

// NewMediaService connects the media library, whose configuration is required.
func NewMediaService(
	ctx context.Context,
	cfg *configs.Media,
	store *infrastructure.MediaStore,
) (*MediaService, error) {
	if cfg == nil {
		return nil, errors.New("media is required")
	}

	objects, err := blob.NewRustFSStore(ctx, &cfg.S3)
	if err != nil {
		return nil, err
	}

	logger := slog.With("service", "media")
	key, _ := base64.StdEncoding.DecodeString(cfg.SigningKey)
	if len(key) == 0 {
		key = make([]byte, 32)
		_, _ = rand.Read(key)
		logger.Warn("media.signing_key is not set, media urls will not survive a restart")
	}

	maxUpload := cfg.MaxUploadBytes
	if maxUpload <= 0 {
		maxUpload = configs.DefaultMaxUploadBytes
	}

	return &MediaService{
		store:      store,
		objects:    objects,
		signingKey: key,
		maxUpload:  maxUpload,
		logger:     logger,
	}, nil
}

func (s *MediaService) GetObjectStore() blob.ObjectStore {
	return s.objects
}

// Upload stores an uploaded file in the user's library: an image, a pdf or a markdown document. The media type
// is sniffed from the bytes rather than trusted from the client; a file the user already uploaded for the same
// purpose returns the existing media. The purpose is empty for a library file, or domain.MediaPurposeMask for
// the mask of an image edit.
func (s *MediaService) Upload(
	ctx context.Context,
	userID int64,
	body io.Reader,
	name string,
	purpose string,
) (*domain.Media, error) {
	source := infrastructure.MediaSourceUploaded
	switch purpose {
	case "":
	case domain.MediaPurposeMask:
		source = infrastructure.MediaSourceMask
	default:
		return nil, fmt.Errorf("%w: unknown purpose %q", ErrMediaUnsupported, purpose)
	}

	data, err := io.ReadAll(io.LimitReader(body, s.maxUpload+1))
	if err != nil {
		return nil, err
	}

	if int64(len(data)) > s.maxUpload {
		return nil, ErrMediaTooLarge
	}

	name = sanitizeMediaName(name)
	mediaType, ok := detectMediaType(data, name)
	if !ok {
		return nil, ErrMediaUnsupported
	}

	if source == infrastructure.MediaSourceMask && mediaType != underlying.MediaTypeImagePNG {
		return nil, fmt.Errorf("%w: a mask must be a png", ErrMediaUnsupported)
	}

	digest := sha256.Sum256(data)
	existing, err := s.store.FindBySHA256(ctx, userID, hex.EncodeToString(digest[:]))
	if err != nil {
		return nil, err
	}

	if existing != nil && existing.Source == source {
		return s.present(existing), nil
	}

	model, err := s.Save(ctx, userID, data, mediaType, &infrastructure.MediaModel{
		Source: source,
		Name:   name,
	})
	if err != nil {
		return nil, err
	}

	return s.present(model), nil
}

func (s *MediaService) Get(ctx context.Context, userID int64, id string) (*domain.Media, error) {
	model, err := s.get(ctx, userID, id)
	if err != nil {
		return nil, err
	}

	if model == nil {
		return nil, database.ErrRecordNotFound
	}

	return s.present(model), nil
}

func (s *MediaService) GetModel(
	ctx context.Context,
	userID int64,
	id string,
) (*infrastructure.MediaModel, error) {
	model, err := s.get(ctx, userID, id)
	return model, err
}

func (s *MediaService) List(
	ctx context.Context,
	userID int64,
	req *domain.MediaPageRequest,
) (*domain.MediaPage, error) {
	limit := req.Limit
	if limit <= 0 || limit > 100 {
		limit = domain.DefaultPaginationSize
	}

	source := infrastructure.MediaSource(req.Source)
	switch source {
	case "",
		infrastructure.MediaSourceUploaded,
		infrastructure.MediaSourceGenerated,
		infrastructure.MediaSourceMask:
	default:
		return nil, fmt.Errorf("unknown media source %q", req.Source)
	}

	mediaTypes, err := mediaTypesOfKinds(req.Kind)
	if err != nil {
		return nil, err
	}

	models, err := s.store.List(ctx, userID, source, mediaTypes, max(req.From, 0), limit)
	if err != nil {
		return nil, err
	}

	page := &domain.MediaPage{Items: make([]*domain.Media, 0, len(models))}
	for _, model := range models {
		page.Items = append(page.Items, s.present(model))
	}

	if int64(len(models)) == limit {
		page.Next = models[len(models)-1].ID
	}

	return page, nil
}

// Delete soft deletes the media; the object is removed too, as a deleted media is never served again. Messages
// referencing it render a placeholder.
func (s *MediaService) Delete(ctx context.Context, userID int64, id string) error {
	model, err := s.get(ctx, userID, id)
	if err != nil {
		return err
	}

	if model == nil {
		return database.ErrRecordNotFound
	}

	deleted, err := s.store.Delete(ctx, userID, id)
	if err != nil {
		return err
	}

	if !deleted {
		return database.ErrRecordNotFound
	}

	if err := s.objects.Delete(ctx, model.ObjectKey); err != nil {
		s.logger.Warn("failed to delete media object", "media_id", id, "err", err)
	}

	return nil
}

// MediaObject is the content of a media with the file name it was uploaded with, empty for a generated one.
type MediaObject struct {
	*blob.Object
	Name string
}

// Content opens the bytes of a media authorized by a signed url.
func (s *MediaService) Content(ctx context.Context, id string, query url.Values) (*MediaObject, error) {
	expires, err := strconv.ParseInt(query.Get("exp"), 10, 64)
	signature := []byte(query.Get("sig"))
	if err != nil || time.Now().Unix() > expires || !hmac.Equal([]byte(s.sign(id, expires)), signature) {
		return nil, ErrMediaURLInvalid
	}

	model, err := s.store.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	if model == nil {
		return nil, database.ErrRecordNotFound
	}

	object, err := s.objects.Get(ctx, model.ObjectKey)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, database.ErrRecordNotFound
	}

	if err != nil {
		return nil, err
	}

	return &MediaObject{Object: object, Name: model.Name}, nil
}

// Reference returns the message reference of the user's media, ex: for an attachment, or nil when the user has
// no such media.
func (s *MediaService) Reference(
	ctx context.Context,
	userID int64,
	id string,
) (*underlying.MediaContent, error) {
	model, err := s.store.Get(ctx, userID, id)
	if err != nil || model == nil {
		return nil, err
	}

	reference := underlying.NewMediaReference(
		model.MediaID,
		underlying.MediaType(model.MediaType),
		model.Prompt,
	)
	return reference.WithName(model.Name), nil
}

// ForUser binds the library to the user and conversation of a request, as the agent sees it.
func (s *MediaService) ForUser(userID int64, conversationID string) underlying.MediaStore {
	return &userMediaStore{service: s, userID: userID, conversationID: conversationID}
}

// SignedURL is the url a client loads the media content from, without auth header: the signature is the
// credential. It is relative to the api server.
func (s *MediaService) SignedURL(id string) string {
	expires := time.Now().Add(mediaURLTTL).Unix()
	return fmt.Sprintf(
		"/api/v1/media/%s/content?exp=%d&sig=%s", url.PathEscape(id), expires, s.sign(id, expires))
}

func (s *MediaService) sign(id string, expires int64) string {
	mac := hmac.New(sha256.New, s.signingKey)
	fmt.Fprintf(mac, "%s:%d", id, expires)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *MediaService) get(ctx context.Context, userID int64, id string) (*infrastructure.MediaModel, error) {
	return s.store.Get(ctx, userID, id)
}

// load returns the media with its bytes, or nil when the user has no such media.
func (s *MediaService) load(ctx context.Context, userID int64, id string) (*underlying.MediaContent, error) {
	model, err := s.store.Get(ctx, userID, id)
	if err != nil || model == nil {
		return nil, err
	}

	object, err := s.objects.Get(ctx, model.ObjectKey)
	if errors.Is(err, blob.ErrNotFound) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}
	defer object.Body.Close()

	data, err := io.ReadAll(object.Body)
	if err != nil {
		return nil, err
	}

	media := underlying.NewMediaContentFromData(underlying.MediaType(model.MediaType), data)
	media.Alt = model.Prompt
	media.Name = model.Name
	return media, nil
}

// Save puts the bytes in the object store, then records the media; the record fields not derived from the bytes
// come with template. The media gets a new id when the template has none, and one that is taken fails with a
// unique violation (see database.IsUniqueViolation). The bytes are not checked, neither their size nor their
// type.
func (s *MediaService) Save(
	ctx context.Context,
	userID int64,
	data []byte,
	mediaType underlying.MediaType,
	template *infrastructure.MediaModel,
) (*infrastructure.MediaModel, error) {
	digest := sha256.Sum256(data)
	model := *template
	if model.MediaID == "" {
		model.MediaID = "med_" + hex.EncodeToString(randomBytes(16))
	}
	model.UserID = userID
	model.MediaType = string(mediaType)
	model.Size = int64(len(data))
	// Unique to this call: when the id is taken, the object removed below must not be the one of the media
	// holding it.
	model.ObjectKey = fmt.Sprintf("%d/%s-%s", userID, model.MediaID, hex.EncodeToString(randomBytes(8)))
	model.SHA256 = hex.EncodeToString(digest[:])
	if config, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		model.Width, model.Height = config.Width, config.Height
	}

	err := s.objects.Put(ctx, model.ObjectKey, bytes.NewReader(data), model.Size, model.MediaType)
	if err != nil {
		return nil, fmt.Errorf("store media object: %w", err)
	}

	if err := s.store.Create(ctx, &model); err != nil {
		if err := s.objects.Delete(context.WithoutCancel(ctx), model.ObjectKey); err != nil {
			s.logger.Warn(
				"failed to remove the object of an unrecorded media",
				"media_id", model.MediaID,
				"err", err,
			)
		}

		return nil, err
	}

	return &model, nil
}

func (s *MediaService) present(model *infrastructure.MediaModel) *domain.Media {
	return &domain.Media{
		ID:                   model.MediaID,
		Source:               string(model.Source),
		MediaType:            model.MediaType,
		Size:                 model.Size,
		Width:                model.Width,
		Height:               model.Height,
		Name:                 model.Name,
		Prompt:               model.Prompt,
		OriginConversationID: model.OriginConversationID,
		URL:                  s.SignedURL(model.MediaID),
		CreatedAt:            model.CreatedAt,
	}
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// userMediaStore is the media library of one user, as the agent of one request sees it.
type userMediaStore struct {
	service        *MediaService
	userID         int64
	conversationID string
}

func (u *userMediaStore) Load(ctx context.Context, id string) (*underlying.MediaContent, error) {
	return u.service.load(ctx, u.userID, id)
}

func (u *userMediaStore) Save(
	ctx context.Context,
	media *underlying.MediaContent,
	meta *underlying.MediaMeta,
) (*underlying.MediaContent, error) {
	if !media.MediaType.Image() || len(media.Data) == 0 {
		return nil, fmt.Errorf("cannot save media of type %q without bytes", media.MediaType)
	}

	template := &infrastructure.MediaModel{
		Source:               infrastructure.MediaSourceGenerated,
		OriginConversationID: u.conversationID,
	}
	if meta != nil {
		template.Prompt = meta.Prompt
		template.OriginMessageID = meta.MessageID
	}

	model, err := u.service.Save(ctx, u.userID, media.Data, media.MediaType, template)
	if err != nil {
		return nil, err
	}

	return underlying.NewMediaReference(model.MediaID, media.MediaType, model.Prompt), nil
}

// PresentMessages returns the messages with a signed url on every media reference, see the function
// PresentMessages.
func (s *MediaService) PresentMessages(
	_ context.Context,
	messages []*underlying.Message,
) []*underlying.Message {
	if s == nil {
		return messages
	}

	return PresentMessages(messages, s.SignedURL)
}

// PresentMessage is PresentMessages for one message.
func (s *MediaService) PresentMessage(message *underlying.Message) *underlying.Message {
	if s == nil {
		return message
	}

	return presentMessage(message, s.SignedURL)
}

// PresentMessages returns the messages with the url clients load every media reference from, as urlOf gives it
// for the id of the media; an empty one is left out. Messages holding references are copied, so the url never
// reaches the stored history or the agent's context. The media of the copies are domain contents: they are
// meant to be marshaled, not to be read as underlying ones.
func PresentMessages(messages []*underlying.Message, urlOf func(id string) string) []*underlying.Message {
	presented := make([]*underlying.Message, 0, len(messages))
	for _, message := range messages {
		presented = append(presented, presentMessage(message, urlOf))
	}

	return presented
}

func presentMessage(message *underlying.Message, urlOf func(id string) string) *underlying.Message {
	if message == nil || !hasMediaReference(message) {
		return message
	}

	contents := make(underlying.MessageContents, 0, len(message.Contents))
	for _, content := range message.Contents {
		switch c := content.(type) {
		case *underlying.MediaContent:
			contents = append(contents, presentMedia(c, urlOf))
		case *underlying.ToolResultContent:
			if len(c.Media) == 0 {
				contents = append(contents, c)
				continue
			}

			result := &domain.ToolResultContent{
				Result: c,
				Media:  make([]*domain.MediaContent, 0, len(c.Media)),
			}
			for _, media := range c.Media {
				result.Media = append(result.Media, presentMedia(media, urlOf))
			}
			contents = append(contents, result)
		default:
			contents = append(contents, content)
		}
	}

	return &underlying.Message{ID: message.ID, Role: message.Role, Contents: contents}
}

// presentMedia sets the url of a media library reference; any other media is presented without one.
func presentMedia(media *underlying.MediaContent, urlOf func(id string) string) *domain.MediaContent {
	presented := &domain.MediaContent{Media: media}
	if id, ok := media.MediaID(); ok {
		presented.URL = urlOf(id)
	}

	return presented
}

func hasMediaReference(message *underlying.Message) bool {
	for _, content := range message.Contents {
		switch c := content.(type) {
		case *underlying.MediaContent:
			if strings.HasPrefix(c.URI, underlying.MediaURIScheme) {
				return true
			}
		case *underlying.ToolResultContent:
			if len(c.Media) > 0 {
				return true
			}
		}
	}

	return false
}
