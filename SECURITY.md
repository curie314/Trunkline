# Security

## Reporting a problem

Please do not open a public issue. On GitHub, open the **Security** tab of this repository and choose
**Report a vulnerability**. Only the maintainers see it.

Say which version you use (`trunkline version`), what an attacker could do, and how to repeat it. Leave out
real phone numbers, addresses and keys.

## Supported versions

Fixes go into the newest release. Upgrading keeps settings and data: extract the new version and run
`sudo ./install.sh upgrade`.

## What Trunkline protects, and what it does not

- It answers only on its own machine until you choose otherwise with `--listen`.
- Passwords are stored as bcrypt hashes. Session tokens, agent keys and recovery codes are stored as SHA-256
  hashes. The secret behind phone codes has to be stored readable, so **protect the database file and its backups**.
- The database holds phone numbers and SIP messages without encryption. Use disk encryption if you need it.
- Someone with root on the machine can read and change everything, including the activity record.
- The optional direct HEP port (`-hep`) has neither encryption nor a key. Use it only on a private network.
- The agent only sends data. The server cannot run commands on an Asterisk machine or change its settings.
