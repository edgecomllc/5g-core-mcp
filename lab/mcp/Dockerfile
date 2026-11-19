FROM python:3.14-slim@sha256:9aaa474097d094040649f2162a627c0049b408f52138d980916788d80f04802f

ENV PYTHONUNBUFFERED=1

# requirements.txt pins every package, including dependencies, to a version and its file hashes.
COPY requirements.txt /app/requirements.txt
RUN pip install --no-cache-dir --disable-pip-version-check --root-user-action=ignore --require-hashes \
        -r /app/requirements.txt

COPY server.py /app/server.py
USER nobody
CMD ["python", "/app/server.py"]
