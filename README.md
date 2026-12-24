# Trunkline


https://github.com/user-attachments/assets/6ed4f803-a45f-4535-b19d-85ffcfb22916





[![CI](https://github.com/curie314/Trunkline/actions/workflows/ci.yml/badge.svg)](https://github.com/curie314/Trunkline/actions/workflows/ci.yml)

Self-hosted monitoring for Asterisk and FreePBX call centers (PJSIP), also behind Kamailio. See live calls, ASR, ACD and voice quality, search
every call, and open its SIP trace when something went wrong. One program and one database file on your own
server. Nothing is sent anywhere else.

![Overview: active calls, ASR, ACD, NER and calls over time](docs/screenshots/overview.png)

| | |
|---|---|
| ![Trace of a failed call with an explanation](docs/screenshots/trace.png) | ![Call search](docs/screenshots/search.png) |
| ![Live calls](docs/screenshots/live.png) | ![Queues and agents](docs/screenshots/queues.png) |

The video and the pictures show generated sample data.

- **Overview:** active calls, ASR, ACD, NER, post-dial delay, voice quality, per carrier and over time
- **What is wrong now:** the overview names the carrier or server behind failed calls, with a link to them
- **Live calls:** every call in progress, updated every two seconds
- **Call search:** one row per call, by number, address, result, SIP code, duration, time or Call-ID, with CSV export
- **Call trace:** the SIP message flow of both legs, also through a Kamailio in front, a plain explanation of what went wrong, pcap download
- **pcap files:** open a capture from tcpdump or Wireshark and look at it the same way
- **Queues and agents, phones and their registrations, server load**
- **Alerts** on any of these figures, in the interface and by webhook (Slack, Mattermost and others)
- **Accounts:** administrators, and users who see only their own company, with or without traces and whole numbers
- **Second sign-in step** with any authenticator app, and a record of who opened or changed what

## Try it with sample data

Download `trunkline.tar.gz` from the [latest release](https://github.com/curie314/Trunkline/releases/latest),
then:

    tar xzf trunkline.tar.gz && cd trunkline
    ./bin/trunkline-linux-amd64 server -demo -db /tmp/trunkline-demo/demo.db

Use `trunkline-linux-arm64` on a Raspberry Pi or another ARM machine. Open http://localhost:8080 and sign in
as `admin` with the password it prints. All traffic is generated. To check the download first, put
`SHA256SUMS` from the release next to it and run `sha256sum -c SHA256SUMS`.

## Install

You need a Linux machine with systemd, x86-64 or ARM64. It can be the Asterisk server itself, or a
separate machine, which is better for busy systems.

**1. The monitoring server**

    sudo ./install.sh server

It asks from where you want to open the page, then prints its address and the first password:

- **From my own network:** open `https://` and the machine's address from any computer on that network.
- **From anywhere on the internet:** offered if the machine has a public address itself. It suggests a phone
  code for everyone, and prints the firewall rule that lets in only the addresses you use.
- **Only on this machine:** the most closed. From elsewhere it needs an `ssh -L` command that stays open.

Run `sudo ./install.sh server --listen ADDRESS` to change it later: one of the machine's addresses,
`0.0.0.0` for all of them, or `127.0.0.1` for this machine only. In a script, where nobody can answer, it
stays closed until you give `--listen`. At a cloud provider that maps a public address to the machine, the
provider's firewall decides who gets in, also with the first choice.

It encrypts with a certificate it makes
itself. To use your own: `--cert fullchain.pem --cert-key key.pem` (the user `trunkline` must be able to
read both).

With Docker instead of systemd: `sudo ./install.sh docker` asks the same question. See
[docs/DOCKER.md](docs/DOCKER.md).

**2. Each Asterisk server**

Go to **Servers, Add a server**. It shows the exact steps with your key filled in:

1. Run `sudo ./install.sh agent ...` on the Asterisk server.
2. Turn on `hep.conf`, so Asterisk hands its PJSIP messages to the agent.
3. Load `res_hep`, `res_hep_pjsip` and `res_hep_rtcp`. No restart, and running calls are not affected.
4. For queue figures, add a read-only login to `manager.conf`.
5. Run `sudo ./install.sh check`.

**FreePBX:** choose FreePBX as the platform. Then one command does all of these steps. See
[docs/FREEPBX.md](docs/FREEPBX.md).

**Kamailio in front of Asterisk:** choose Kamailio as the platform and connect it as well. A call then appears
as one trace through all servers, and counts once. See [docs/KAMAILIO.md](docs/KAMAILIO.md).

**The check** changes nothing. It looks for what usually goes wrong: a service that stopped, a refused key,
`hep.conf` pointing elsewhere, modules that are not loaded or that `modules.conf` skips after the next
restart, a manager login that fails, a full disk. It prints the fix for each.

No queue yet? `TEST-QUEUE.md` adds a small one to try, and takes it out again.

Then set the call capacity and name your carriers under **Servers, Edit**.

If your Asterisk uses `chan_sip`, add `--sniff 5060` to the agent command. It then reads SIP from the
network instead, so skip steps 2 and 3. This cannot read SIP over TLS and has no voice quality figures.

## How figures are counted

Trunkline counts **call legs**. A caller connected to an agent is two legs: one from the carrier, one to
the phone. Filter by direction or carrier to look at one side. A leg that passes through Kamailio and Asterisk
counts once when all servers are selected.

| Figure | Meaning |
|---|---|
| ASR | answered legs / legs with a known outcome |
| NER | answered, busy, unanswered or given up by the caller / legs with a known outcome |
| ACD | average time from answer to hang-up; calls without a hang-up are left out |
| PDD | time from INVITE to the first ringing signal |
| MOS | estimated from the codec and from the loss and jitter that Asterisk reports; see below |

**MOS** uses a simplified ITU-T G.107 model with the codec values of G.113 (Amendment 2, 2007). A clean
G.711 call scores 4.4 and a clean G.729 call 4.1, because G.729 itself costs quality. Delay is not known, so
it is left out. G.722 and Opus are counted like G.711, which undersells them. It is an estimate: use it to
compare calls and to spot trouble, not as a contract figure.

Inbound and outbound are seen from the Asterisk server. They depend on its own IP addresses, which the
agent reports. If the server is behind NAT, add its public address under **Servers, Edit**.

Call search shows one row per call and lists its legs when you open it. The figures above the list and the CSV
file count legs. When Asterisk does not say which legs belong together, Trunkline matches them by number and time
and says so. The second leg must start within a minute of the first, while that one is still open.

The overview names a carrier when it failed or refused at least 5 calls in the last hour, and at least 20% of those
sent to it. The same limits hold for calls that a server itself refused, and for calls with poor audio (MOS under 3.6).

## Privacy

- Call audio is never captured. Only SIP signalling and quality figures are.
- SIP still contains phone numbers. Check your local rules, and set how long to keep it (below).
- Password responses in SIP are blanked before they are stored.
- **Access:** a user set to "Figures only" sees every figure, but the last five digits of outside numbers are
  hidden, and traces, pcap, CSV export and searching by number are closed.
- **Activity** under Settings keeps who did what, from which address, for a year. It includes the numbers of
  the calls that were opened. It does not note that somebody looked at the live list or browsed without a
  number. Someone with root on the machine can change the database, so it is not proof against them.
- **Sign-in** slows down guessing: 10 tries per address and account, 20 per address, 100 per account, each in
  10 minutes. Easy passwords are refused. Each user can add a **phone code** from an authenticator app under
  Settings and gets eight recovery codes. `-require-phone-code` makes everyone do so. A private network is
  still the better place for Trunkline than the open internet.
- Agents send over HTTPS. The optional direct HEP port (`-hep`) is not encrypted; use it only on a private network.

## Settings

Put server options in `/etc/trunkline/server.env`, then run `sudo systemctl restart trunkline`:

    TRUNKLINE_OPTIONS=-keep-traces 7 -keep-calls 90

| Option | Default | |
|---|---|---|
| `-keep-traces` | 14 | days to keep SIP traces |
| `-keep-calls` | 180 | days to keep call records and load history |
| `-keep-activity` | 365 | days to keep the record of who did what |
| `-require-phone-code` | off | nobody gets further than setting up a phone code until they have one |
| `-max-call` | 6h | close an answered call with no hang-up after this long |
| `-trust-proxy` | off | when behind your own reverse proxy |
| `-hep` | off | also accept plain HEP3, such as `:9060` |

Disk use is roughly 16 KB per call leg for the time traces are kept: about 100 MB an hour at 100 calls at once
that last two minutes each. Longer calls add more, because voice quality is reported every few seconds.

- **Backup:** `sqlite3 /var/lib/trunkline/trunkline.db ".backup backup.db"` works while it runs.
- **Forgotten password:** `sudo -u trunkline env TRUNKLINE_PASSWORD='new password' trunkline password -db /var/lib/trunkline/trunkline.db`
- **Lost phone:** an administrator can turn the phone code off under Settings. For the only administrator: `sudo -u trunkline trunkline password -user admin -clear-phone-code -db /var/lib/trunkline/trunkline.db`
- **Upgrade:** extract the new version and run `sudo ./install.sh upgrade` in it. Settings, accounts and data stay.
- **Go back:** `sudo mv /usr/local/bin/trunkline.previous /usr/local/bin/trunkline`, then restart `trunkline` and `trunkline-agent`.
- **Logs:** `journalctl -u trunkline` or `-u trunkline-agent`.
- **Remove:** `sudo ./install.sh remove server` or `agent`. Data stays until you delete it.

## Load test

See what your own machine can take. Asterisk calls a test phone inside this program, a few calls at first and
then more, with real audio in both directions:

    sudo trunkline loadtest -max 50

It shows CPU and memory of Asterisk and Trunkline at every step, and compares the calls made with the calls
recorded. It needs no password and changes no settings. The test phone listens on `127.0.0.1` only, so no call
leaves the machine.

- **Ctrl+C** hangs up everything and stops. If the test is killed, Asterisk ends its calls after 90 seconds.
- It stops by itself above 70% CPU, below 1000 MB of free memory, or above 80 degrees. Change the first two
  with `-max-cpu` and `-min-memory`.
- `-watch https://www.example.com` also stops when a website on the same machine becomes slow or fails.
- It does not start while other calls are in progress.

The calls go through your first PJSIP endpoint; choose another with `-endpoint`. That phone shows as in use
meanwhile. The calls are named `loadtest-...`, appear in Call search and in Asterisk's own call records, and
**count in ASR, ACD and the other figures**. An endpoint that only allows encrypted audio cannot be used.

## Measured load

Two Asterisk 20 systems called each other with real G.711 audio through the monitored one, 60 to 180 seconds
per call, for 8 minutes at each level. Trunkline and its agent ran on the same machine as the monitored
Asterisk (4 cores of a 2.3 GHz Xeon), with one person watching the live page.

| | 100 calls (214 legs) | 483 calls (966 legs) |
|---|---|---|
| New calls per second | 0.9 | 3.9 |
| Asterisk itself | 52% of one core | 161% of one core |
| Agent | 1.7% of one core, 18 MB | 4.5% of one core, 19 MB |
| Monitoring server | 2.1% of one core, 57 MB | 5.3% of one core, 113 MB |
| Agent to server | 68 kbit/s | 267 kbit/s |
| Database growth | 97 MB an hour | 443 MB an hour |
| Slowest page answer | 18 ms | 99 ms |

All 2,874 calls that Asterisk wrote to its own call records during the run were in Trunkline with both legs
and the same result, and durations within half a second. With HEP switched off, Asterisk used about 6% less
CPU per call, which is close to what varies from run to run. A slower machine such as a Raspberry Pi was not
measured and will use a larger share of a core.

## Limits of this version

- It watches only. It cannot hang up calls or change anything on Asterisk.
- One database file on one machine: no clustering.
- No LDAP or single sign-on.
- Tested on Asterisk 20.6 and 22.11 with PJSIP: over UDP on both, over TCP and TLS on 22.11. Other versions
  that have the `res_hep` modules should work but were not tried.
- FreePBX was tested as version 17.0.21 on Asterisk 22.12, in a container. See [docs/FREEPBX.md](docs/FREEPBX.md).
- Kamailio was tested as versions 5.7.4 and 6.0.5 in front of two Asterisk 20.6 servers, over UDP, TCP and TLS. See [docs/KAMAILIO.md](docs/KAMAILIO.md).
- WebRTC phones (SIP over WebSocket) were not tested.

## Build from source

Needs Go 1.27+ and Node 22+.

    ./build.sh        # interface, tests, both binaries, release archive

| Path | |
|---|---|
| `internal/sip`, `hep`, `packet` | SIP, HEP3 and pcap |
| `internal/engine` | follows calls, stores them, explains failures |
| `internal/api` | accounts, web API, alerts |
| `internal/agent` | runs on the Asterisk server |
| `internal/demo` | sample traffic |
| `internal/loadtest` | test calls and what they cost |
| `web` | interface (React, TypeScript) |

## Help and contributing

Questions and bugs: [open an issue](https://github.com/curie314/Trunkline/issues), without real numbers or
captures in it. Security problems: see [SECURITY.md](SECURITY.md). Changes: see
[CONTRIBUTING.md](CONTRIBUTING.md) and [CHANGELOG.md](CHANGELOG.md).

## License

Trunkline is free software under the [GNU Affero General Public License, version 3](LICENSE). You may use,
change and share it, also commercially. If you give others a changed version, or let them use one over a
network, you must offer them its source code under the same license.

It contains software by others under the MIT, BSD and SIL Open Font licenses. Their texts are in
`THIRD-PARTY-LICENSES.txt` in each release. Asterisk is a trademark of Sangoma Technologies; this project is
independent of it.
