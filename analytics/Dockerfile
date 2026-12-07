FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    HOME=/tmp \
    DUCKDB_EXTENSION_DIRECTORY=/opt/duckdb-extensions

WORKDIR /app

RUN pip install --no-cache-dir duckdb==1.2.1 && \
    mkdir -p /opt/duckdb-extensions && \
    python3 -c "import duckdb; c=duckdb.connect(); c.execute(\"SET extension_directory='/opt/duckdb-extensions'; INSTALL httpfs; INSTALL json; INSTALL parquet;\")" && \
    chmod -R a+rX /opt/duckdb-extensions

COPY server.py /app/server.py

USER 65532:65532
EXPOSE 8096

ENTRYPOINT ["python3", "/app/server.py"]
