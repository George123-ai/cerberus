FROM python:3.12-alpine

RUN adduser -D -u 10001 sandboxuser

WORKDIR /app
USER sandboxuser

CMD ["python3", "/app/main.py"]