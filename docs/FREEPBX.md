# Trunkline with FreePBX

1. In Trunkline, open **Servers, Add a server** and choose **FreePBX** as the platform.
2. Copy the Trunkline folder to the FreePBX machine and run the command it shows, as root:

       sudo ./install.sh agent --server https://... --key ... --pin ... --freepbx yes

That is all. The last lines should say that everything checked is fine. Running calls are not interrupted.

## What it changes

| File in `/etc/asterisk` | |
|---|---|
| `hep.conf` | tells Asterisk to hand its SIP messages to the agent on the same machine. The old file is kept as `hep.conf.before-trunkline` |
| `manager_custom.conf` | gets a login called `trunkline` that can read queues, from this machine only. Your own lines stay |

FreePBX does not write to either file, so **Apply Config** and `fwconsole restart` leave them alone. Nothing
is changed in FreePBX's database or in the files it generates.

The command stops without changing anything if Asterisk already sends its SIP somewhere else, such as to
Homer, because Asterisk can only send it to one place.

## Good to know

- **Check:** `sudo ./install.sh check` changes nothing and says how to fix what it finds.
- **Queues** have the numbers they have in FreePBX, and agents their names.
- **Skipped modules:** if `check` says that `modules.conf` skips the HEP modules, use the command it prints, or
  take them off the list under **Admin, Asterisk Modules**.
- **Manager port:** FreePBX leaves Asterisk's manager port 5038 open on every address. Its logins work only from
  the machine itself, but keep the port closed in your firewall.
- **Trunkline on the FreePBX machine itself** works too. To open its page, allow port 8443 in FreePBX's
  firewall for your own network.
- **chan_sip:** for old extensions that use it, leave out `--freepbx yes` and add `--sniff 5060`.
- **Remove:** `sudo ./install.sh remove agent` puts `hep.conf` back and deletes the login.

## Tested

FreePBX 17.0.21 on Asterisk 22.12 in a container: extensions, calls between them, voice quality, Apply Config,
a restart, and removal. The queue in that test was written by hand in Asterisk's own format, because FreePBX's
Queues module could not be downloaded there. Not tried: the official FreePBX image with systemd, FreePBX's
firewall, and FreePBX 16 and older.
