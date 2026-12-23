# A small queue to try Trunkline with

This adds a second phone (101), a queue you reach by dialing 620, and a read-only login for Trunkline.
Phone 100 and the numbers you already have keep working, and Asterisk is not restarted. Everything new
goes into three files of its own, plus one line at the end of three existing files.

Run the blocks in order, in one terminal, on the Asterisk server. They assume the dialplan context
`internal` and a phone `100`; change those names if yours differ.

## 1. Look first, and make a copy

```sh
sudo cp -a /etc/asterisk /etc/asterisk.before-queue
sudo asterisk -rx "pjsip show endpoint 101" | head -3
sudo asterisk -rx "dialplan show 620@internal"
sudo asterisk -rx "module show like app_queue"
```

The first two answers should say that 101 and 620 do not exist. The last should show `app_queue.so` as
`Running`. If it does not, run `sudo asterisk -rx "module load app_queue.so"`.

## 2. The phone, the queue and the number

```sh
PASS=$(openssl rand -hex 12)

sudo tee /etc/asterisk/trunkline_test_pjsip.conf >/dev/null <<EOF
[101]
type=endpoint
context=internal
disallow=all
allow=ulaw,alaw
auth=101
aors=101
rtp_symmetric=yes
force_rport=yes
rewrite_contact=yes
direct_media=no

[101]
type=auth
auth_type=userpass
username=101
password=$PASS

[101]
type=aor
max_contacts=1
remove_existing=yes
qualify_frequency=30
EOF

sudo tee /etc/asterisk/trunkline_test_queues.conf >/dev/null <<EOF
[trunkline-test]
strategy=ringall
timeout=15
retry=3
ringinuse=no
servicelevel=20
member => PJSIP/100,0,Phone 100,PJSIP/100
member => PJSIP/101,0,Phone 101,PJSIP/101
EOF

sudo tee /etc/asterisk/trunkline_test_extensions.conf >/dev/null <<EOF
[internal](+)
exten => 620,1,Answer()
 same => n,Queue(trunkline-test,,,,60)
 same => n,Hangup()
EOF

for f in pjsip queues extensions; do
  printf '\n#include "trunkline_test_%s.conf"\n' $f | sudo tee -a /etc/asterisk/$f.conf >/dev/null
done
sudo chown --reference=/etc/asterisk/pjsip.conf /etc/asterisk/trunkline_test_*.conf
sudo chmod --reference=/etc/asterisk/pjsip.conf /etc/asterisk/trunkline_test_*.conf

sudo asterisk -rx "module reload res_pjsip.so"
sudo asterisk -rx "dialplan reload"
sudo asterisk -rx "queue reload all"
echo "Password for phone 101: $PASS"
```

Check it:

```sh
sudo asterisk -rx "pjsip show endpoint 100" | grep -m1 "Endpoint:  100"
sudo asterisk -rx "pjsip show endpoint 101" | grep -m1 "Endpoint:  101"
sudo asterisk -rx "queue show trunkline-test"
```

## 3. The second phone

Install a SIP app on a second phone or computer. Use the same server address as phone 100, username `101`
and the password printed above.

## 4. The login for queue figures

See what the manager is set to now:

```sh
sudo grep -nE '^\[|^(enabled|port|bindaddr)' /etc/asterisk/manager.conf
```

If it says `enabled = no`, nothing uses the manager yet. Turn it on for this machine only:

```sh
sudo sed -i -E 's/^enabled *=.*/enabled = yes/; s/^;? *bindaddr *=.*/bindaddr = 127.0.0.1/' /etc/asterisk/manager.conf
```

If it already says `enabled = yes`, skip that command, because something else may rely on those settings.
Then add the login and give it to Trunkline. Run this in the folder of the new Trunkline version:

```sh
SECRET=$(openssl rand -hex 12)
sudo tee -a /etc/asterisk/manager.conf >/dev/null <<EOF

[trunkline]
secret = $SECRET
deny = 0.0.0.0/0.0.0.0
permit = 127.0.0.1/255.255.255.255
read = agent
write = reporting
EOF
sudo asterisk -rx "manager reload"
sudo ./install.sh agent --ami-user trunkline --ami-secret $SECRET
```

It ends with a list. You want to see `Queue figures can be read: 1 queue(s).`

## 5. Try it

Open **Queues** in Trunkline, then:

1. Dial 620 from phone 100. Phone 101 rings. Answer, talk for a while, hang up. The queue shows one
   answered call, the wait and the talk time.
2. Dial 620 again and hang up before anyone answers. It counts as abandoned.
3. Close the app on phone 101. Within a minute or two it shows as offline.

Queue totals are Asterisk's own. They start from zero when the queue is reloaded with its statistics or
Asterisk restarts.

## Take it out again

```sh
for f in pjsip queues extensions; do
  sudo sed -i "/^#include \"trunkline_test_$f.conf\"$/d" /etc/asterisk/$f.conf
done
sudo rm /etc/asterisk/trunkline_test_pjsip.conf /etc/asterisk/trunkline_test_queues.conf /etc/asterisk/trunkline_test_extensions.conf
sudo asterisk -rx "module reload res_pjsip.so"
sudo asterisk -rx "dialplan reload"
sudo asterisk -rx "queue reload all"
```

The Trunkline login in `manager.conf` can stay. The copy from step 1 is in `/etc/asterisk.before-queue`.
