FROM python:3.12.12-slim-bookworm AS source
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1
WORKDIR /app
COPY deploy/discovery-fixtures/server.py /app/server.py
USER 10001:10001

FROM source AS test
COPY deploy/discovery-fixtures/test_server.py /app/test_server.py
RUN python -m unittest -v test_server

FROM source AS runtime
EXPOSE 8090
ENTRYPOINT ["python", "/app/server.py"]
