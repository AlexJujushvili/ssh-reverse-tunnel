# rssh — Reverse SSH Tunnel (Go)

ორი პატარა პროგრამა, რომელიც საშუალებას გაძლევთ დისტანციურ კომპიუტერზე (NAT/Firewall-ის მიღმა) შეხვიდეთ **ჩვეულებრივი `ssh` კლიენტით** მესამე მხარის სერვერის საშუალებით.



## როგორ მუშაობს

```
თქვენ (სტანდარტული ssh/sftp)
    |
    |  ssh -p 55000 root@141.147.61.240
    v
┌──────────────────────────────────────────┐
│ Cloud server (საჯარო IP)                 │
│ rssh-server :2222                        │
│   └─ reverse listen 0.0.0.0:55000 <------┼--- გამავალი SSH კავშირი (მუდმივი)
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

1. **`rssh-agent`** (დისტანციური მანქანა) აინიცირებს SSH სერვერს ლოკალურად და გამავალ კავშირს ხსნის მესამე მხარის სერვერზე (ტუნელი).
2. ტუნელზე ითხოვს reverse port forward-ს (`ExposeOnCloud`).
3. როცა ტუნელის ამ პორტზე ვინმე უკავშირდება, კავშირი agent-ს მიეწოდება და agent თავის ჩაშენებულ SSH-ზე დააკავშირებს.
4. თქვენ უკავშირდებით ჩვეულებრივი `ssh`/`scp`/`sftp` კლიენტით — სპეციალური კლიენტი არ გჭირდებათ.

## კომპონენტები

| ბინარი | სად ეშვება | რას აკეთებს |
|---|---|---|
| `rssh-server` | ტუნელის სერვერი (მაგ. `141.147.61.240`)  | იღებს agent-ების reverse კავშირებს და ხსნის პორტს |
| `rssh-agent` | დისტანციურ კომპიუტერზე (NAT/Firewall-ის მიღმა) | უკავშირდება ტუნელის სერვერს და ასაჯაროებს ლოკალურ SSH-ს |

### პორტები: ორი განსხვავებული რამ

1. **`2222` — აგენტის შესასვლელი პორტი სერვერზე (გვირაბი).** აგენტი ამით უკავშირდება cloud-ს (`ServerAddr` აგენტში, `ListenAddr` სერვერზე). ეს პორტი *ყველა* აგენტისთვის ერთი და იგივეა და ჩვეულებრივ არ იცვლება; თუ შეცვლი, ორივე მხარეს ერთნაირად უნდა შეცვალო.
2. **გამოსაჩენი პორტი (დიაპაზონი `55000–65000`) — შენი შესვლის პორტი.** აგენტი ამ პორტს ხსნის cloud-ზე (`ExposeOnCloud` აგენტში) და შენ ამით შედიხარ (`ssh -p 55000 ...`). სასურველ პორტს **ხელით აქ ცვლი** — აგენტის `cmd/rssh-agent/main.go`-ში `ExposeOnCloud`-ის რიცხვს, მერე აგენტს ხელახლა აწყობ.

მაგალითად, ორი კლიენტით:

| აგენტი | შედის სერვერზე (`ServerAddr`) | გამოაქვს (`ExposeOnCloud`) | შენ შედიხარ |
|---|---|---|---|
| კლიენტი 1 | `141.147.61.240:2222` | `0.0.0.0:55000` | `ssh -p 55000 root@141.147.61.240` |
| კლიენტი 2 | `141.147.61.240:2222` | `0.0.0.0:55001` | `ssh -p 55001 root@141.147.61.240` |

ერთი პორტის ორჯერ დაკავება შეუძლებელია — მეორე აგენტს სერვერი უარს ეტყვის (`forward bind denied` / `request remote forward ... denied`). პორტი `0`-ის (`0.0.0.0:0`) მითითებისას სერვერი თავად ანიჭებს თავისუფალ პორტს დიაპაზონიდან.

## კონფიგურაცია (კოდში, კომპილირებამდე)

### 1) Cloud: `cmd/rssh-server/main.go`

```go
ListenAddr       = "0.0.0.0:2222"        // agent-ების შემომავალი პორტი cloud-ზე
HostKeyFileName  = "rssh_server_host_key" // შეიქმნება ავტომატურად პროგრამის გვერდით

TunnelUser       = "tunnel"               // agent-ის ავტორიზაცია (უნდა ემთხვეოდეს agent-ს)
TunnelPassword   = "ChangeThisStrongPassword123!" // agent-ის ავტორიზაცია (უნდა ემთხვეოდეს agent-ს)

AllowAnyBind     = true                   // true = agent-ს შეუძლია 0.0.0.0-ზე გამოფენა (expose)
ExposePortMin    = 55000                  // agent-ებს შეუძლიათ პორტების ეს დიაპაზონი გამოიყენონ
ExposePortMax    = 65000                  // (ორივე ჩათვლით); პორტი 0-ის მოთხოვნისას სერვერი აქედან ანიჭებს
LogLevel         = "info"
```

### 2) Remote/NAT: `cmd/rssh-agent/main.go`

```go
ServerAddr     = "141.147.61.240:2222"    // cloud სერვერის მისამართი
TunnelUser     = "tunnel"                 // იგივე, რაც server-ზე
TunnelPassword = "ChangeThisStrongPassword123!" // იგივე, რაც server-ზე

ExposeOnCloud  = []string{"0.0.0.0:55000"} // cloud-ზე გამოსაჩენი პორტ(ებ)ი; "0.0.0.0:0" = სერვერმა ანიჭოს დიაპაზონიდან

LoginUser      = "root"                   // SSH ლოგინი (რასაც ssh-ში წერთ)
LoginPassword  = "ChangeMeRemotePassword!" // SSH პაროლი (რასაც ssh ითხოვს)

AgentHostKeyFileName = "rssh_agent_host_key" // შეიქმნება ავტომატურად
Shell = ""                                 // ცარიელი = Windows-ზე cmd.exe, სხვაგან $SHELL ან /bin/sh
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

კომპილირება (Cross-compile - მაგ. cloud-იდან Windows agent-ის ასაწყობად):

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
# 1) სერვერზე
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
ssh -p 55000 root@141.147.61.240
```

- პორტი = `ExposeOnCloud`-ის პორტი (ამ კონფიგურაციით `55000`). თუ აგენტში `0.0.0.0:0` გიწერიათ, პორტს cloud სერვერი ანიჭებს დიაპაზონიდან (`55000–65000`) — რეალური პორტი აგენტის ლოგში წერია (`forwarding` ხაზი, `remote=` ველი).
- ერთ cloud სერვერთან რამდენიმე აგენტი ერთდროულად მუშაობს, თუ თითოეულს საკუთარი პორტი აქვს დიაპაზონში (მაგ. `55000`, `55001`, ...) — ერთი პორტის ორჯერ დაკავება შეუძლებელია.
- მომხმარებელი = `LoginUser` (ამ კონფიგურაციით `root`)
- პაროლი = `LoginPassword` (რაც agent-ის კოდში მიუთითეთ)

## ფაილების გადაცემა (SCP / SFTP)

SCP:
```bash
# ატვირთვა remote-ზე
scp -P 55000 ./localfile.txt root@141.147.61.240:/tmp/

# ჩამოტვირთვა remote-იდან
scp -P 55000 root@141.147.61.240:/tmp/remotefile.txt ./
```

SFTP:
```bash
sftp -P 55000 root@141.147.61.240
```

> SFTP-ს აგენტი თავად ემსახურება (ჩაშენებული SFTP სერვერი) — დისტანციურ მანქანაზე არაფრის დაყენება არ სჭირდება, Windows-ზეც მუშაობს. თუ სისტემური `sftp-server` ბინარი არსებობს, აგენტი უპირატესობას მას ანიჭებს.

## Windows-ზე remote მანქანა

- ნაგულისხმევი shell არის `cmd.exe` (`%ComSpec%`), ინტერაქტიული სესია იწყება მწვანე `[rssh]` prompt-ით, რომ ადგილობრივ ტერმინალში არ აგერიოს. საკუთარი `PROMPT` გარემოს ცვლადის მითითების შემთხვევაში აგენტი მას პატივს სცემს.
- Windows-ზე ნამდვილი PTY არ არსებობს (`creack/pty` Windows-ზე არ მუშაობს), ამიტომ shell პაიპებით მუშაობს: აკრეფილი ჩანს, Enter ბრძანებას ასრულებს, Backspace/Ctrl-C (ხაზის გაუქმება)/Ctrl-U მუშაობს. ისრის ღილაკები, ისტორია, tab-კომპლიშენი და სრულეკრანიანი პროგრამები არ მუშაობს; Ctrl-C მიმდინარე ბრძანებას ვერ წყვეტს.
- SFTP სესია Windows-ზე იწყება `C:\`-დან (SSH shell კი — მომხმარებლის Home საქაღალდიდან). აბსოლუტური ბილიკები `/C:/Users/...` ფორმით მიეთითება.
- ადმინისტრატორის პრივილეგია ჩვეულებრივ არ სჭირდება: წვდომა დამოკიდებულია აგენტის გაშვების მომხმარებლის უფლებებზე. დაცულ ადგილებში (`C:\Windows`, `C:\Program Files`) ჩაწერა ჩვეულებრივი მომხმარებლისთვის უარყოფილი იქნება.

## Firewall / პორტები

Cloud სერვერზე ღია უნდა იყოს:

| პორტი | ვინ უკავშირდება | მიზანი |
|---|---:|---|
| `2222/tcp` | remote agent | agent → cloud მართვის/გვირაბის კავშირი |
| `55000-65000/tcp` | თქვენი ssh კლიენტი | თქვენ → cloud → remote (ბევრი აგენტისთვის — თითოეულზე მისი პორტი) |

Oracle Cloud-ზე ასევე გახსენით VCN Security List / NSG-ში (Ingress TCP `2222`, `55000-65000`).

Ubuntu-ზე (თუ ufw/iptables ბლოკავს):
```bash
sudo ufw allow 2222/tcp
sudo ufw allow 55000:65000/tcp
# ან
sudo iptables -I INPUT -p tcp --dport 2222 -j ACCEPT
sudo iptables -I INPUT -p tcp --dport 55000:65000 -j ACCEPT
```

შემოწმება cloud-ზე:
```bash
sudo ss -ltnp | grep -E '2222|55000'
```
აგენტის პორტი (მაგ. `55000`) გამოჩნდება მხოლოდ მაშინ, როცა `rssh-agent` უკვე დაკავშირებულია cloud-თან. პორტი `0`-ის შემთხვევაში რეალურ პორტს აგენტის ლოგი აჩვენებს.

## პრობლემების მოგვარება

- **SSH პაროლი არ მიიღება** — შეამოწმეთ `LoginPassword`/`LoginUser` *agent*-ის კოდში და დარწმუნდით, რომ agent ხელახლა ააწყვეთ და გაუშვით ახალი ბინარით. (`TunnelPassword` არ არის SSH login-ის პაროლი.)
- **Connection refused / timeout აგენტის პორტზე** — agent არ არის დაკავშირებული, ან firewall ბლოკავს (`55000-65000` დიაპაზონი ღიაა?). იხილეთ `rssh-agent.log` (იქ წერია რეალური პორტი) და cloud-ზე `rssh-server.log`-ში `forward bind denied` ხომ არ წერია — აგენტმა სერვერის დიაპაზონს გარეთ პორტი მოითხოვა.
- **agent ვერ უკავშირდება** — cloud-ზე `rssh-server` გაშვებულია? `2222` პორტი ღიაა? `TunnelPassword` server-სა და agent-ში ერთნაირია?
- **`Permission denied` ბევრჯერ** — მომხმარებელი ან პაროლი არ ემთხვევა `LoginUser`/`LoginPassword`-ს.
- **SFTP არ მუშაობს** — შეამოწმეთ `rssh-agent.log`: `password auth ok`-ის შემდეგ `start sftp failed` ხომ არ წერია. ძველ აგენტს Windows-ზე `sftp-server` ბინარი სჭირდებოდა და პაროლი სწორიც რომ ყოფილიყო, კავშირი მაინც წყდებოდა — განაახლეთ აგენტი (ჩაშენებული SFTP სერვერით `openssh-sftp-server`-ის დაყენება აღარ არის საჭირო).
- **`REMOTE HOST IDENTIFICATION HAS CHANGED`** — აგენტის host key შეიცვალა (მაგ. `rssh-agent.exe` სხვა საქაღალდიდან გაეშვა `rssh_agent_host_key` ფაილის გარეშე და ახალი გენერირდა). ჯერ შეამოწმეთ fingerprint-ი აგენტის გვერდით არსებული key ფაილთან (`ssh-keygen -lf rssh_agent_host_key`), და მხოლოდ დამთხვევის შემთხვევაში წაშალეთ ძველი ჩანაწერი: `ssh-keygen -R "[<cloud-ip>]:<port>"`, მერე ხელახლა დაუკავშირდით და მიიღეთ ახალი key. `rssh_agent_host_key` ფაილი exe-ის გვერდით შეინახეთ.
- **პაროლის ორჯერ მოთხოვნა** — OpenSSH ჯერ keyboard-interactive-ს ცდილობს; თუ პირველი შეყვანა უარყოფილია, მეორე მცდელობაზე password მეთოდზე გადადის. `rssh-agent.log`-ში `keyboard-interactive auth failed` იწერება უარყოფისას — შეყვანეთ სწორად `LoginPassword` პირველივეჯ.
- **პორტი შეიცვალა, მაგრამ ძველი მუშაობს** — ძველი ბინარული ფაილი გაქვთ გაშვებული; გადააკომპილირეთ და თავიდან გაუშვით.

## უსაფრთხოების შენიშვნები

- კომპილირებამდე შეცვალეთ ორივე პაროლი ძლიერი მნიშვნელობებით.
- `LoginPassword`/`TunnelPassword` ინახება კოდში — ბინარული ფაილი ან კოდი არ გააზიაროთ.
- firewall-ში `55000-65000` (SSH exposed ports) შეზღუდეთ თქვენი IP მისამართით, თუ შესაძლებელია.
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
