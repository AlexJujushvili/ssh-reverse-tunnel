set CGO_ENABLED=0
set GOOS=linux
set GOARCH=amd64
go build -o ./bin/rssh-server ./cmd/rssh-server

go build -o ./bin/rssh-agent ./cmd/rssh-agent


