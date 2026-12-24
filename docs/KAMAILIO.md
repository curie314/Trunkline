# Trunkline with Kamailio

For call centers where Kamailio stands in front of one or more Asterisk servers. Connect both, and a call shows
up as one: from the carrier through Kamailio and Asterisk to the phone, in one trace.

It does not matter whether Kamailio handles incoming calls, outgoing calls or both, or whether the phones
register on Kamailio or on Asterisk.

## Connect Kamailio

1. In Trunkline, open **Servers, Add a server** and choose **Kamailio** as the platform.
2. Copy the Trunkline folder to the Kamailio machine and run the command it shows.
3. Choose how the agent gets the SIP messages:

**a) Kamailio hands them over.** Add this to `/etc/kamailio/kamailio.cfg`, directly below the line
`loadmodule "sl.so"`. Between `#!ifdef` and `#!endif` it may have no effect:

    loadmodule "siptrace.so"
    modparam("siptrace", "trace_on", 1)
    modparam("siptrace", "trace_mode", 1)
    modparam("siptrace", "trace_to_database", 0)
    modparam("siptrace", "trace_sl_acks", 0)
    modparam("siptrace", "hep_mode_on", 1)
    modparam("siptrace", "hep_version", 3)
    modparam("siptrace", "duplicate_uri", "sip:127.0.0.1:9060")

Then check the file and restart Kamailio at a quiet time:

    sudo kamailio -c
    sudo systemctl restart kamailio

Kamailio needs a UDP address to send from. If yours listens only on TCP or TLS, its log says "no corresponding
listening socket" and nothing arrives. Then also add this line near the other `listen` lines. It is not
reachable from other machines:

    listen=udp:127.0.0.1:5062

**b) The agent reads them from the network.** Nothing changes in Kamailio and it is not restarted:

    sudo ./install.sh agent --sniff 5060

List other ports with commas in between. `--sniff no` goes back to a).

| | a) `siptrace` | b) `--sniff` |
|---|---|---|
| Change to `kamailio.cfg` and a restart | yes | no |
| SIP over TLS | yes | no |
| Kamailio already sends to Homer or the like | no, this way of tracing sends to one place only | yes |

4. Connect every Asterisk server behind it as usual, see the [README](../README.md#install).
5. Run `sudo ./install.sh check` on the Kamailio machine. It changes nothing and says how to fix what it finds.

## What you see

- **Call search** shows a call as one row. Open it to see each leg, with every server it passed in the last column.
- **Live calls** shows each leg once, also with its servers.
- **Call trace** joins what Kamailio and Asterisk recorded. A message both of them saw appears once. If their
  clocks differ, Trunkline lines them up by the messages both have.
- **An explanation** of which server or carrier gave the error first, which ones only passed it on, and which
  server did not reply at all.
- **Calls that Kamailio refuses itself.** Asterisk never sees these.
- **The real carriers.** Asterisk sees only Kamailio's address. Name the carriers under the Kamailio server.

## How it is counted

Kamailio passes a call on under the same Call-ID, so Asterisk and Kamailio record the same leg. With all
servers selected, Trunkline counts it once and uses Kamailio's record. Voice quality in it comes from Asterisk,
because no audio is measured on Kamailio. With one server selected, you see everything that server handled.

A call from a carrier to an agent is still two legs, as without Kamailio: one to Asterisk, one from Asterisk.

A Kamailio that is open to the internet also refuses calls from scanners. These are real attempts and lower the
ASR. Select an Asterisk server to look at the calls without them.

**Inbound and outbound:** a call that comes from a connected Asterisk is outbound, every other one is inbound.
So with only Kamailio connected, everything counts as inbound.

## Which legs belong together

Asterisk starts a new Call-ID for the second leg. Trunkline matches the two by number and time and says so in
Call search and in the trace. The end of a long number is enough, so a prefix such as 9 does not matter. When Asterisk changes both
the caller and the called number, or many calls have the same ones, let Asterisk say it. In `extensions.conf`:

    [trunkline]
    exten => s,1,Set(PJSIP_HEADER(add,X-Call-ID)=${ARG1})
     same => n,Return()

and add this option to your `Dial` lines for calls that came in over PJSIP:

    Dial(PJSIP/...,30,b(trunkline^s^1(${CHANNEL(pjsip,call-id)})))

The header also goes to the carrier unless Kamailio takes it out with `remove_hf("X-Call-ID")`.

## Tested

Kamailio 5.7.4 and 6.0.5 in front of two Asterisk 20.6 servers: incoming calls, outgoing calls, calls between
phones registered on Kamailio, busy, no answer, wrong number, a call refused by Kamailio, a carrier that fails, and
an Asterisk server that is down while Kamailio moves on to the next one.

| | UDP | TCP | TLS |
|---|---|---|---|
| a) `siptrace` | 5.7.4, 6.0.5 | 5.7.4 | 5.7.4, 6.0.5 |
| b) `--sniff` | 5.7.4 | 6.0.5 | not possible |

Not tried: WebSocket, Kamailio and Asterisk on the same machine, several Kamailio servers in a row, RTPengine, and
OpenSIPS. The `siptrace` settings above are in Kamailio's own documentation since version 5.0.
