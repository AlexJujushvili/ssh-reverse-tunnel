# rssh — Reverse SSH Tunnel (Go)

ორი პატარა Go პროგრამა, რომელიც საშუალებას გაძლევთ დისტანციურ კომპიუტერზე (NAT/Firewall-ის მიღმა, საჯარო IP-ის გარეშე) შეხვიდეთ **ჩვეულებრივი `ssh` კლიენტით** ღრუბლოვანი (cloud) სერვერის საშუალებით.

პარამეტრები და პაროლები ფლაგებით არ გადაეცემა — ყველაფერი ჩაწერილია კოდში (კომპილირებამდე ასწორებთ და უბრალოდ უშვებთ).

## როგორ მუშაობს

```
თქვენ (სტანდარტული ssh/sftp)
    |
    |  ssh -p 2223 root@141.147.61.240
    v
┌──────────────────────────────────────────┐
│ Cloud server (საჯარო IP)                 │
│ rssh-server :2222                        │
│   └─ reverse listen 0.0.0.0:2223  <------┼--- გამავალი SSH კავშირი (მუდმივი)
└──────────────────────────────────────────┘          |
                                         NAT/Firewall (შემომავალი არ საჭიროა)
                                                      |
                                           ┌──────────┴───────────┐
                                           │ Remote PC (NAT-ში)   │
                                           │ rssh-agent           │
                                           │  ├─ ჩაშენებული SSH   │
                                           │  └─ shell / sftp     │
                                           └──────────────────────┘
```

1. **`rssh-agent`** (დისტანციური მანქანა) აინიცირებს ჩაშენებულ მინი-SSH სერვერს ლოკალურად და გამავალ კავშირს ხსნის ღრუბლოვან სერვერზე.
2. ღრუბლოვან სერვერზე ითხოვს reverse port forward-ს (`ExposeOnCloud`).
3. როცა ღრუბლოვანი სერვერის ამ პორტზე ვინმე უკავშირდება, კავშირი agent-ს მიეწოდება და agent თავის ჩაშენებულ SSH-ზე გადააბამს.
4. თქვენ უკავშირდებით ჩვეულებრივი `ssh`/`scp`/`sftp` კლიენტით — სპეციალური კლიენტი არ გჭირდებათ.

## კომპონენტები

| ბინარი | სად ეშვება | რას აკეთებს |
|---|---|---|
| `rssh-server` | ღრუბლოვან/საჯარო სერვერზე (მაგ. `141.147.61.240`) | იღებს agent-ების reverse კავშირებს და ხსნის პორტს |
| `rssh-agent` | დისტანციურ კომპიუტერზე (NAT/Firewall-ის მიღმა) | უკავშირდება ღრუბლოვან სერვერს და აქვეყნებს ლოკალურ SSH-ს |

## კონფიგურაცია (კოდში, კომპილირებამდე)

### 1) Cloud: `cmd/rssh-server/main.go`

```go
ListenAddr       = "0.0.0.0:2222"        // agent-ების შემომავალი პორტი cloud-ზე
HostKeyFileName  = "rssh_server_host_key" // შეიქმნება ავტომატურად პროგრამის გვერდით

TunnelUser       = "tunnel"               // agent-ის ავტორიზაცია (უნდა ემთხვეოდეს agent-ს)
TunnelPassword   = "ChangeThisStrongPassword123!" // agent-ის ავტორიზაცია (უნდა ემთხვეოდეს agent-ს)

AllowAnyBind     = true                   // true = agent-ს შეუძლია 0.0.0.0-ზე გამოფენა (expose)
LogLevel         = "info"
```

### 2) Remote/NAT: `cmd/rssh-agent/main.go`

```go
ServerAddr     = "141.147.61.240:2222"    // cloud სერვერის მისამართი
TunnelUser     = "tunnel"                 // იგივე, რაც server-ზე
TunnelPassword = "ChangeThisStrongPassword123!" // იგივე, რაც server-ზე

ExposeOnCloud  = "0.0.0.0:2223"           // cloud-ზე გამოსაჩენი პორტი

LoginUser      = "root"                   // SSH ლოგინი (რასაც ssh-ში წერთ)
LoginPassword  = "ChangeMeRemotePassword!" // SSH პაროლი (რასაც ssh ითხოვს)

AgentHostKeyFileName = "rssh_agent_host_key" // შეიქმნება ავტომატურად
Shell = ""                                 // ცარიელი = $SHELL ან /bin/sh
```

### მნიშვნელოვანი: ორი პაროლია

- `TunnelPassword` — **შიდა** პაროლი agent↔server კავშირისთვის. ორივე ფაილში **ერთნაირი** უნდა იყოს. ამას SSH კლიენტში არ იყენებთ.
- `LoginPassword` — პაროლი, რომელსაც **სტანდარტული `ssh`** ითხოვს დისტანციურზე შესვლისას (`LoginUser`-თან ერთად). ეს მხოლოდ agent-შია.

## კომპილირება (Build)

საჭიროა Go (1.22+).

```bash
# cloud-ზე (Linux)
go build -o rssh-server ./cmd/rssh-server

# დისტანციურ მანქანაზე (იმავე OS/arch-ზე)
go build -o rssh-agent ./cmd/rssh-agent
```

ჯვარედინი კომპილირება (Cross-compile - მაგ. cloud-იდან Windows agent-ის ასაწყობად):

```bash
# Windows agent
GOOS=windows GOARCH=amd64 go build -o rssh-agent.exe ./cmd/rssh-agent

# Linux agent
GOOS=linux GOARCH=amd64 go build -o rssh-agent ./cmd/rssh-agent

# Linux server
GOOS=linux GOARCH=amd64 go build -o rssh-server ./cmd/rssh-server
```

ან `make build` (აწყობს ორივეს `bin/`-ში მიმდინარე პლატფორმისთვის).

> კოდის შეცვლის შემდეგ შესაბამისი ბინარული ფაილი ხელახლა უნდა ააწყოთ (დააბილდოთ).

## გაშვება

არგუმენტები არ არის — უბრალოდ გაუშვით:

```bash
# 1) Cloud სერვერზე
./rssh-server

# 2) დისტანციურ (NAT-ის მიღმა) კომპიუტერზე
./rssh-agent
```

Windows-ზე `rssh-agent.exe`-ზე ორმაგი კლიკიც (double-click) საკმარისია. პროგრამა მუდმივად მუშაობს და კავშირის გაწყვეტისას ავტომატურად უკავშირდება თავიდან.

პროგრამის გვერდით შეიქმნება ლოგ ფაილები:
- `rssh-server.log` / `rssh-agent.log`
- host key ფაილები (`rssh_server_host_key`, `rssh_agent_host_key`)

## დაკავშირება (სტანდარტული SSH)

მას შემდეგ, რაც agent დაუკავშირდება server-ს:

```bash
ssh -p 2223 root@141.147.61.240
```

- პორტი = `ExposeOnCloud`-ის პორტი (ამ კონფიგურაციით `2223`)
- მომხმარებელი = `LoginUser` (ამ კონფიგურაციით `root`)
- პაროლი = `LoginPassword` (რაც agent-ის კოდში მიუთითეთ)

## ფაილების გადაცემა (SCP / SFTP)

SCP:
```bash
# ატვირთვა remote-ზე
scp -P 2223 ./localfile.txt root@141.147.61.240:/tmp/

# ჩამოტვირთვა remote-იდან
scp -P 2223 root@141.147.61.240:/tmp/remotefile.txt ./
```

SFTP:
```bash
sftp -P 2223 root@141.147.61.240
```

> SFTP-ს აგენტი თავად ემსახურება (ჩაშენებული SFTP სერვერი) — დისტანციურ მანქანაზე არაფრის დაყენება არ სჭირდება, Windows-ზეც მუშაობს. თუ სისტემური `sftp-server` ბინარი არსებობს, აგენტი უპირატესობას მას ანიჭებს.

## Firewall / პორტები

Cloud სერვერზე ღია უნდა იყოს:

| პორტი | ვინ უკავშირდება | მიზანი |
|---|---:|---|
| `2222/tcp` | remote agent | agent → cloud მართვის/გვირაბის კავშირი |
| `2223/tcp` | თქვენი ssh კლიენტი | თქვენ → cloud → remote (გამოსაყენებელი SSH პორტი) |

Oracle Cloud-ზე ასევე გახსენით VCN Security List / NSG-ში (Ingress TCP `2222`, `2223`).

Ubuntu-ზე (თუ ufw/iptables ბლოკავს):
```bash
sudo ufw allow 2222/tcp
sudo ufw allow 2223/tcp
# ან
sudo iptables -I INPUT -p tcp --dport 2222 -j ACCEPT
sudo iptables -I INPUT -p tcp --dport 2223 -j ACCEPT
```

შემოწმება cloud-ზე:
```bash
sudo ss -ltnp | grep -E '2222|2223'
```
`2223` გამოჩნდება მხოლოდ მაშინ, როცა `rssh-agent` უკვე დაკავშირებულია cloud-თან.

## პრობლემების მოგვარება

- **SSH პაროლი არ მიიღება** — შეამოწმეთ `LoginPassword`/`LoginUser` *agent*-ის კოდში და დარწმუნდით, რომ agent ხელახლა ააწყვეთ და გაუშვით ახალი ბინარით. (`TunnelPassword` არ არის SSH login-ის პაროლი.)
- **Connection refused / timeout 2223-ზე** — agent არ არის დაკავშირებული, ან firewall ბლოკავს. იხილეთ `rssh-agent.log` და cloud-ზე შეამოწმეთ `ss -ltnp | grep 2223`.
- **agent ვერ უკავშირდება** — cloud-ზე `rssh-server` გაშვებულია? `2222` პორტი ღიაა? `TunnelPassword` server-სა და agent-ში ერთნაირია?
- **`Permission denied` ბევრჯერ** — მომხმარებელი ან პაროლი არ ემთხვევა `LoginUser`/`LoginPassword`-ს.
- **SFTP არ მუშაობს** — შეამოწმეთ `rssh-agent.log`: `password auth ok`-ის შემდეგ `start sftp failed`-ი ხომ არ წერია. (ჩაშენებული SFTP სერვერის გამო `openssh-sftp-server`-ის დაყენება აღარ არის საჭირო.)
- **პორტი შეიცვალა, მაგრამ ძველი მუშაობს** — ძველი ბინარული ფაილი გაქვთ გაშვებული; გადააკომპილირეთ და თავიდან გაუშვით.

## უსაფრთხოების შენიშვნები

- კომპილირებამდე შეცვალეთ ორივე პაროლი ძლიერი მნიშვნელობებით.
- `LoginPassword`/`TunnelPassword` ინახება კოდში — ბინარული ფაილი ან კოდი არ გააზიაროთ.
- firewall-ში `2223` (SSH exposed port) შეზღუდეთ თქვენი IP მისამართით, თუ შესაძლებელია.
- `2222` (agent port) ასევე სასურველია შეიზღუდოს remote მანქანის IP მისამართით.
- agent გამავალ კავშირს იყენებს (reverse tunnel) — remote მხარეს შემომავალი (inbound) port forwarding არ გჭირდებათ.

## ტესტები

```bash
go test -count=1 ./...
```

## პროექტის სტრუქტურა

```
cmd/
  rssh-server/   # cloud relay (entrypoint)
  rssh-agent/    # remote agent + embedded SSH server (entrypoint)
internal/
  server/        # cloud-side reverse-forward SSH server
  agentssh/      # embedded SSH server (shell/exec/sftp, password auth)
  tunnel/        # reverse tunnel client + reconnect + keepalive
  auth/          # SSH auth helpers
  config/        # config/types used by tunnel
```
