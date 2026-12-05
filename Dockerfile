# Portable multi-stage build: a static binary, no architecture-specific
# dependencies, no shell in the final image.
FROM golang:1.27-alpine AS build

WORKDIR /src

# Cache the module download separately from the source copy.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# CGO is off so the binary is static and runs on distroless/static.
ENV CGO_ENABLED=0
RUN go build -trimpath -o /bin/finance-agent ./cmd/finance-agent

FROM gcr.io/distroless/static:nonroot

# The working directory holds formats.json, which analyze reads by default.
WORKDIR /app

COPY --from=build /bin/finance-agent /bin/finance-agent
COPY formats.json /app/formats.json

# Web view and notification webhook share one process and one port.
EXPOSE 8080

ENTRYPOINT ["/bin/finance-agent"]
CMD ["serve"]
