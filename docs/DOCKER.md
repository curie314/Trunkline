# Trunkline with Docker

Needs Docker with the compose plugin. The image is made on your machine from the downloaded folder.
Nothing is fetched from a registry except the small Alpine base image. In a copy of the repository, it also
builds the program from source, which takes a few minutes the first time.

## The monitoring server

    sudo ./install.sh docker

It asks from where you want to open the page, starts it, and prints the address and the first password. To
change the choice later, run it again with `--listen ADDRESS` or `--phone-code yes`.

Or by hand: `docker compose up -d`, then `docker compose logs trunkline` for the password. Settings go into a
file called `.env` next to `compose.yaml`:

| | Default | |
|---|---|---|
| `TRUNKLINE_LISTEN` | 127.0.0.1 | the address of this machine to answer on; `0.0.0.0` for all |
| `TRUNKLINE_PORT` | 8443 | |
| `TRUNKLINE_OPTIONS` | | such as `-keep-traces 7 -require-phone-code`; see Settings in the README |

**Firewall:** Docker opens a published port past ufw and most other rules. To let in only one address:

    sudo iptables -I DOCKER-USER -i eth0 -p tcp -m conntrack --ctorigdstport 8443 ! -s 203.0.113.5 -j DROP

- **Upgrade:** extract the new version, copy your `.env` into it, run `docker compose up -d` there. The data stays.
- **Backup:** `docker compose stop`, `docker compose cp trunkline:/data ./backup`, `docker compose start`.
- **Forgotten password:** `docker compose exec -e TRUNKLINE_PASSWORD='new password' trunkline trunkline password -db /data/trunkline.db`
- **Your own certificate:** put a proxy such as Caddy or nginx in front and add `-trust-proxy` to `TRUNKLINE_OPTIONS`.
- **Remove:** `docker compose down`. With `-v` it also deletes all calls and accounts.

## The agent

If Asterisk runs directly on a machine with systemd, use `sudo ./install.sh agent` as shown under **Servers**. It
works with a server in Docker too. For an Asterisk in a container:

1. Give Asterisk the `hep.conf`, the modules and the manager login from **Servers, Connection steps**, inside its
   container. The address `127.0.0.1` stays as it is, because the agent shares Asterisk's network. For FreePBX, put
   the login into `manager_custom.conf`.
2. Put this into a file `agent.env` next to `compose.agent.yaml`, with the values from the command that Trunkline shows:

       ASTERISK_NETWORK=container:NAME-OF-THE-ASTERISK-CONTAINER
       TRUNKLINE_SERVER=https://192.168.1.20:8443
       TRUNKLINE_KEY=...
       TRUNKLINE_PIN=...
       AMI_USER=trunkline
       AMI_SECRET=...

   For an Asterisk on the machine itself, use `ASTERISK_NETWORK=host`.
3. Start it: `docker compose -f compose.agent.yaml --env-file agent.env up -d`

If Trunkline runs in Docker on the same machine and answers only there, connect Asterisk to its network with
`docker network connect trunkline_default NAME-OF-THE-ASTERISK-CONTAINER` and use `https://trunkline:8443`.

After the Asterisk container is made again, start the agent again as well, with `--force-recreate`.

- `--sniff` for `chan_sip`, `install.sh check` and `trunkline loadtest` are not available in the agent's container.
- CPU, memory and uptime are those of the whole machine; network figures are those of Asterisk's container.
