# Changelog

## Next version

- Call search shows one row per call. Open it to see each leg; when the legs were matched by number and time
  it says so. ASR and the other figures, and the CSV file, still count legs
- Call search has one box for a number, an IP address or a Call-ID, and buttons for the last hour, today,
  yesterday and 7 days
- The overview starts with what went wrong in the last hour, such as a carrier that refuses calls, with a link
  to those calls
- Queues where callers wait too long or no agent is ready come first. The agent lists open with a click
- The call trace gives long paths more room
- A search for a whole address no longer finds longer ones that start the same, and finds the carrier of calls
  through Kamailio
- Kamailio in front of Asterisk: connect both, and a call is one trace through all servers. It says which server
  gave the error first and which one did not reply. See `docs/KAMAILIO.md`
- A leg that Kamailio and Asterisk both recorded counts once in all figures, under its real carrier
- `check` looks at Kamailio's `siptrace` settings
- A call over TCP no longer stays open when Asterisk leaves the BYE out of its copy
- `--sniff no` turns reading from the network off again
- The other leg of a call is also found when the PBX added or removed a prefix

## 1.1.0

- The installer asks from where you want to open Trunkline: your own network, the internet, or only this
  machine. No SSH command has to stay open any more. An upgrade keeps the address you have
- `--phone-code yes` for `install.sh server` and `docker` makes everyone sign in with an authenticator app
- FreePBX: `install.sh agent --freepbx yes` sets up FreePBX in one step, `remove agent` takes it out again,
  and `check` gives the right advice for FreePBX. Tested with FreePBX 17.0.21 on Asterisk 22.12
- Docker: `install.sh docker` or `compose.yaml` for the server, `compose.agent.yaml` for the agent
- A server that listens on one address of the network also answers on 127.0.0.1, for an agent beside it

## 1.0.0

First public release.

- Live calls, call search with CSV export, ASR, ACD, NER, post-dial delay and voice quality per carrier
- SIP trace of both legs of a call with an explanation of failures, pcap download, and a viewer for your own pcap files
- Queues and agents, phones and registrations, server load, alerts in the interface and by webhook
- Accounts per company, with or without access to traces and whole numbers, and a record of who did what
- Second sign-in step with an authenticator app, recovery codes, and `-require-phone-code` to require it of everyone
- `trunkline loadtest` to see how many calls a machine can take, with limits that stop it
- `install.sh` with install, upgrade, check and remove, for x86-64 and ARM64
- Tested with Asterisk 20.6 and 22.11
