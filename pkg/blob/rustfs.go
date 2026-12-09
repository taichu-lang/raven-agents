package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type RustFSConfig struct {
	Endpoint  string `yaml:"endpoint"`
	Bucket    string `yaml:"bucket"`
	AccessKey string `yaml:"access_key"`
	SecretKey string `yaml:"secret_key"`
	// Secure enables https towards the RustFS endpoint.
	Secure bool `yaml:"secure"`
}

func (c *RustFSConfig) Validate() error {
	if c.Endpoint == "" || c.Bucket == "" {
		return errors.New("minio endpoint and bucket are required")
	}

	if c.AccessKey == "" || c.SecretKey == "" {
		return errors.New("minio access_key and secret_key are required")
	}

	return nil
}

type RustFSStore struct {
	client *minio.Client
	bucket string
	logger *slog.Logger
}

var _ ObjectStore = (*RustFSStore)(nil)

// NewMinioStore connects to MinIO and creates the bucket when it does not exist yet.
func NewRustFSStore(ctx context.Context, cfg *RustFSConfig) (*RustFSStore, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	client, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: cfg.Secure,
	})
	if err != nil {
		return nil, fmt.Errorf("create minio client: %w", err)
	}

	exists, err := client.BucketExists(ctx, cfg.Bucket)
	if err != nil {
		return nil, fmt.Errorf("check minio bucket: %w", err)
	}

	if !exists {
		if err := client.MakeBucket(ctx, cfg.Bucket, minio.MakeBucketOptions{}); err != nil {
			return nil, fmt.Errorf("create minio bucket: %w", err)
		}
	}

	return &RustFSStore{
		client: client,
		bucket: cfg.Bucket,
		logger: slog.With("blob", "minio", "bucket", cfg.Bucket),
	}, nil
}

func (s *RustFSStore) Put(
	ctx context.Context,
	key string,
	body io.Reader,
	size int64,
	contentType string,
) error {
	_, err := s.client.PutObject(
		ctx,
		s.bucket,
		key,
		body,
		size,
		minio.PutObjectOptions{ContentType: contentType},
	)
	if err != nil {
		s.logger.Error("failed to put object", "key", key, "err", err)
	}

	return err
}

func (s *RustFSStore) Get(ctx context.Context, key string) (*Object, error) {
	object, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}

	// GetObject is lazy: the existence of the object is only known once it is stat'ed.
	info, err := object.Stat()
	if err != nil {
		object.Close()
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, ErrNotFound
		}

		return nil, err
	}

	return &Object{Body: object, Size: info.Size, ContentType: info.ContentType}, nil
}

func (s *RustFSStore) Delete(ctx context.Context, key string) error {
	return s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{})
}
