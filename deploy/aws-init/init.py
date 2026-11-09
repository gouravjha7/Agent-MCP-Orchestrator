"""Idempotent local AWS resource bootstrap. Never targets AWS by default."""
import json
import os
import boto3
from botocore.config import Config
from botocore.exceptions import ClientError
from botocore import UNSIGNED

region = 'us-east-1'
aws_endpoint = os.environ['AWS_ENDPOINT_URL']
s3_endpoint = os.environ['S3_ENDPOINT']
if aws_endpoint != 'http://aws:5000' or s3_endpoint != 'http://object-store:9000':
    raise SystemExit('Local bootstrap only accepts the Compose service endpoints.')

s3 = boto3.client('s3', endpoint_url=s3_endpoint, region_name=region,
    aws_access_key_id=os.environ['S3_ACCESS_KEY'], aws_secret_access_key=os.environ['S3_SECRET_KEY'],
    config=Config(s3={'addressing_style':'path'}, request_checksum_calculation='when_required', response_checksum_validation='when_required'))
bucket = 'orchestrator-artifacts'
try:
    s3.head_bucket(Bucket=bucket)
except ClientError as error:
    if error.response['ResponseMetadata']['HTTPStatusCode'] != 404:
        raise
    s3.create_bucket(Bucket=bucket)
# MinIO does not implement AWS's PutPublicAccessBlock API. A newly created
# bucket has no anonymous policy; verify that instead of implying IAM parity.
anonymous = boto3.client('s3', endpoint_url=s3_endpoint, region_name=region,
    config=Config(signature_version=UNSIGNED, s3={'addressing_style':'path'}))
try:
    anonymous.head_bucket(Bucket=bucket)
except ClientError as error:
    if error.response['ResponseMetadata']['HTTPStatusCode'] != 403:
        raise
else:
    raise SystemExit('Local artifact bucket unexpectedly permits anonymous access.')

kwargs = dict(endpoint_url=aws_endpoint, region_name=region, aws_access_key_id='test', aws_secret_access_key='test')
sqs = boto3.client('sqs', **kwargs)
queue = sqs.create_queue(QueueName='orchestrator-events', Attributes={'MessageRetentionPeriod':'86400','VisibilityTimeout':'30'})
secrets = boto3.client('secretsmanager', **kwargs)
value = json.dumps({'environment':'local', 'model_mode':os.environ.get('MODEL_MODE','deterministic'), 'artifact_bucket':bucket})
try:
    secrets.create_secret(Name='orchestrator/local/runtime', SecretString=value)
except secrets.exceptions.ResourceExistsException:
    secrets.put_secret_value(SecretId='orchestrator/local/runtime', SecretString=value)
for name, variable in [('n8n-mcp', 'N8N_MCP_TOKEN'), ('n8n-a2a', 'A2A_GATEWAY_TOKEN')]:
    secret_id = 'orchestrator/registry/' + name
    secret_value = json.dumps({'bearer_token': os.environ[variable]})
    try:
        secrets.create_secret(Name=secret_id, SecretString=secret_value)
    except secrets.exceptions.ResourceExistsException:
        secrets.put_secret_value(SecretId=secret_id, SecretString=secret_value)
print('Local S3 bucket, SQS event queue, runtime record, and n8n registry credentials are ready.')
