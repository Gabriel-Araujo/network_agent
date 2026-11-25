# NHRP Doctrine

Default posture is hub-and-spoke: NHRP runs only on each tunnel interface the request names, a
spoke registers only with the hubs the request names, and traffic between spokes goes through
the hub until the request asks for shortcut tunnels; a timer changes only with the value the
request gives. Each rule below is met, not applicable for a stated reason, or a regression. The
Source column names the `.rst` section that carries the command or the behaviour the rule rests
on. A behaviour the corpus does not state, proved on a live `frr:10.5.0`, says so.

## Registration Policy

What every NHRP configuration carries, whatever else the request asks for.

| Rule | Source |
|------|--------|
| `ip nhrp network-id` on each tunnel interface the request names, and on no other interface: it enables NHRP on the interface. The ID is a local only parameter, not sent to other NHRP nodes, so `1` serves a router with one NBMA network; interfaces of one NBMA network share one ID | nhrpd › Configuring NHRP |
| `tunnel source <interface>` on every NHRP interface, with the interface the request gives, as every node of the sample configurations writes `tunnel source eth0`. The corpus creates the tunnel with no link device; on `frr:10.5.0`, `tunnel source` binds the tunnel to the interface that reaches the NBMA network, and such a tunnel without `tunnel source` has no NBMA address and registers with no hub | nhrpd › Routing Design; nhrpd › HUB configuration example; nhrpd › Spoke1 configuration; nhrpd › Spoke2 configuration; nhrpd › Spoke3 configuration |
| The tunnel address as a host prefix, `/32`: the corpus assigns it so, and *nhrpd* automatically creates host routes to the tunnel for the hosts it connects to | nhrpd › Routing Design |
| On a spoke, one `ip nhrp nhs` per hub the request names, with the NBMA address it gives, never with `priority`: the `clicmd` ends both forms with `[priority (0-255)]`, and `frr:10.5.0` rejects it; on a hub, none. A spoke registers its address with the NHS, which keeps track of all registered spokes. On `frr:10.5.0`, a spoke with two `ip nhrp nhs` lines registers with both hubs | nhrpd › NHRP; nhrpd › Configuring NHRP; nhrpd › HUB configuration example |
| The routing protocol the request names carries the routes over the tunnels, its lines following its own pack: *nhrpd* never handles routing of prefixes itself. On a hub, it carries the subnet of the tunnel addresses, which should be announced from the hub nodes so that the routing protocol can decide which is the closest hub and determine the relay hub on a prefix basis when no direct tunnel is established, and it redistributes the NHRP routes, which allows the hubs to relay all traffic: in BGP, `network <tunnel subnet>` and `redistribute nhrp`. On `frr:10.5.0`, `network <tunnel subnet>` is not advertised while the subnet is not in the RIB, and the `/32` tunnel addresses do not put it there. On `frr:10.5.0` with one hub, iBGP and the hub as route reflector, a spoke learns the tunnel addresses of the other spokes from `redistribute nhrp`; without it, the spoke receives the routes behind another spoke and has no route to their next hop | nhrpd › Routing Design |
| Above the `interface` block of the tunnel, the warning `! WARNING: FRR does not create the GRE tunnel <tunnel>; it is created on the host`: the corpus creates it with Linux terminal commands, apart from the FRR configuration of each node, and no `clicmd` creates it | nhrpd › Routing Design; nhrpd › HUB configuration example; nhrpd › Spoke1 configuration |
| With no IPsec in the request, `! WARNING: no IPsec protection on <tunnel>` above `tunnel source`: the sample configurations require IPsec on all nodes, the hub and the spokes | nhrpd › IPSec configuration example |

The rest of the tables below apply when the request asks for the feature or gives what it
needs; absent, they add neither a line nor a warning.

## Security

| Rule | Note | Source |
|------|------|--------|
| `tunnel protection vici profile <profile>` on every node of a tunnel the request protects with IPsec, naming the strongSwan connection the request gives, with `! WARNING: strongSwan, patched for nhrpd, must hold the connection <profile>; FRR does not configure it` above it | *nhrpd* needs tight integration with an IKE daemon, and only strongSwan is supported. It connects to strongSwan by VICI over a UNIX socket, `/var/run/charon.vici` by default, and strongSwan needs a few patches applied. The sample connection is `conn dmvpn` of `ipsec.conf`, in transport mode over GRE. On `frr:10.5.0`, a spoke with `tunnel protection` and no strongSwan registers with no hub | nhrpd › Integration with IKE; nhrpd › IPSec configuration example; nhrpd › Spoke1 configuration |
| No `ip nhrp authentication`: each tunnel the request authenticates gets `! WARNING: ip nhrp authentication is left out; add it on the router, never in this file` | Cisco style authentication embeds the plaintext password in the outgoing NHRP packets, at most 8 characters | nhrpd › Configuring NHRP |

## Control Plane Minimization

The `daemons` file enables `nhrpd` the way `ospfd=yes` enables *ospfd*, with *zebra*, to which
*nhrpd* redistributes directly connected neighbors; the routing protocol's daemon follows its
own pack, and any other daemon needs the explicit justification `TECH.md` › Daemons asks for.
NHRP runs on no interface the request did not name. [ospfd › Multi-instance Support; nhrpd › Routing Design; nhrpd › Configuring NHRP]

## Security Regression

Removing the IPsec protection of a tunnel, or adding NHRP to an interface the request did not
name, is built only after a `SECURITY WARNING` and explicit user confirmation. Without the
confirmation, nothing is built. [nhrpd › IPSec configuration example; nhrpd › Spoke1 configuration; nhrpd › Configuring NHRP]

## Performance

| Rule | Note | Source |
|------|------|--------|
| `ip nhrp shortcut` only on a spoke whose request asks for spoke-to-spoke traffic | It enables shortcut tunnels, so that NHCs talk to each other directly after establishing a connection, without going through the hub | nhrpd › Configuring NHRP |
| `ip nhrp redirect` and `nhrp nflog-group <group>` only on a hub whose request asks for spoke-to-spoke traffic, with the NFLOG group the request gives, and `! WARNING: Traffic Indications need an iptables NFLOG rule of group <group> on the host; FRR does not write it` above `nhrp nflog-group` | The hubs send the Traffic Indication messages that trigger the shortcut tunnels, based on the traffic captured by NFLOG, typically the traffic routed from the tunnel back to it, in a rate limited manner. `nhrp nflog-group` sets the group of the kernel NFLOG target, and `ip nhrp redirect` starts sending the traffic notices out of the hub | nhrpd › Hub Functionality |
| `ip nhrp registration no-unique` only on a spoke whose request says it has a dynamic address that could change over time (the corpus does not say which address; this pack reads it as the NBMA address) | It allows the client not to set the unique flag in the NHRP packets, which is useful when a station has a dynamic IP address that could change over time | nhrpd › Configuring NHRP |
| `ip nhrp holdtime` only with the value the request gives, from 1 to 65000 seconds, with a `!` comment stating its effect | The holdtime is the number of seconds before an NBMA address stops being advertised as valid. It also sets how often registration requests go out: by default every one third of the holdtime | nhrpd › Configuring NHRP |
