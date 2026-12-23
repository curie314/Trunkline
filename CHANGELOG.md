# Changelog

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
