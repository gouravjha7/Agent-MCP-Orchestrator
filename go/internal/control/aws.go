package control

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

const contentType = "text/markdown; charset=utf-8"

type Cloud struct {
	S3               *s3.Client
	SQS              *sqs.Client
	Secrets          *secretsmanager.Client
	Presign          *s3.PresignClient
	Bucket, QueueURL string
}

func NewCloud(ctx context.Context, c Config) (*Cloud, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(c.Region), awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(c.S3AccessKey, c.S3SecretKey, "")), awsconfig.WithHTTPClient(&http.Client{Timeout: 15 * time.Second}), awsconfig.WithRetryMaxAttempts(2))
	if err != nil {
		return nil, err
	}
	cfg.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	cfg.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	s3client := s3.NewFromConfig(cfg, func(o *s3.Options) { o.BaseEndpoint = aws.String(c.S3Endpoint); o.UsePathStyle = true })
	mockcfg := cfg.Copy()
	mockcfg.Credentials = credentials.NewStaticCredentialsProvider("test", "test", "")
	sqsclient := sqs.NewFromConfig(mockcfg, func(o *sqs.Options) { o.BaseEndpoint = aws.String(c.AWSEndpoint) })
	secrets := secretsmanager.NewFromConfig(mockcfg, func(o *secretsmanager.Options) { o.BaseEndpoint = aws.String(c.AWSEndpoint) })
	queue, err := sqsclient.GetQueueUrl(ctx, &sqs.GetQueueUrlInput{QueueName: aws.String(c.QueueName)})
	if err != nil {
		return nil, fmt.Errorf("AWS queue bootstrap unavailable: %w", err)
	}
	if _, err = s3client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(c.Bucket)}); err != nil {
		return nil, fmt.Errorf("artifact bucket unavailable: %w", err)
	}
	if _, err = secrets.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String("orchestrator/local/runtime")}); err != nil {
		return nil, fmt.Errorf("runtime secret bootstrap unavailable: %w", err)
	}
	return &Cloud{S3: s3client, SQS: sqsclient, Secrets: secrets, Presign: s3.NewPresignClient(s3client), Bucket: c.Bucket, QueueURL: aws.ToString(queue.QueueUrl)}, nil
}

func (c *Cloud) UploadURL(ctx context.Context, key, content string) (string, error) {
	signed, err := c.Presign.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key), ContentType: aws.String(contentType), Body: bytes.NewReader([]byte(content))}, s3.WithPresignExpires(5*time.Minute))
	if err != nil {
		return "", err
	}
	return signed.URL, nil
}

func (c *Cloud) ReadArtifact(ctx context.Context, key string) ([]byte, error) {
	result, err := c.S3.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key)})
	if err != nil {
		return nil, err
	}
	defer result.Body.Close()
	data, err := io.ReadAll(io.LimitReader(result.Body, 32769))
	if err != nil {
		return nil, err
	}
	if len(data) > 32768 {
		return nil, fmt.Errorf("artifact exceeds size limit")
	}
	return data, nil
}
