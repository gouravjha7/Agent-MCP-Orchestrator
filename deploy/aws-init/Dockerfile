FROM python:3.12.12-slim-bookworm
RUN pip install --no-cache-dir boto3==1.40.70
WORKDIR /app
COPY deploy/aws-init/init.py /app/init.py
USER 10001:10001
ENTRYPOINT ["python", "/app/init.py"]
