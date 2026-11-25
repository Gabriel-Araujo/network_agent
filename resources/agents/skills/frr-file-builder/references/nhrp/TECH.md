# NHRP

NHRP for DMVPN over a GRE tunnel: the NHRP lines of a tunnel interface, hubs (NHS) and spokes
(NHC), registration with one or more hubs, spoke-to-spoke shortcut tunnels and the Traffic
Indications of the hub, the NFLOG group of the hub, IPsec protection by strongSwan, the NHRP
holdtime.

## Scope

This pack writes the NHRP lines of a tunnel interface: the `ip nhrp ...` lines its rules name,
`tunnel source` and `tunnel protection`, and the global `nhrp nflog-group`. The `interface`
header and the `ip address` are the skill body's. The routing protocol that advertises the
routes over the tunnels is written by its own pack; on a hub, this pack writes its
`redistribute nhrp` (in BGP, in `address-family ipv4 unicast`), which the `bgp` pack has no rule
for.

Out of this pack:

- The GRE tunnel, the strongSwan configuration and the iptables NFLOG rules: they live on the
  host, and this file only warns about them.
- Multicast over the tunnels (`nhrp multicast-nflog-group`, `ip nhrp map multicast`), and with
  it the routing protocols that use multicast over the tunnels, such as OSPF, with its
  `ip ospf network point-to-point dmvpn` (`ospfd › Interfaces`): the `clicmd` of
  `ip nhrp map multicast` takes two arguments and names `nhs`, `frr:10.5.0` takes one and
  rejects `nhs`, and no example of the corpus shows the form.
- `ip nhrp mtu`, whose `clicmd` gives no value and which `frr:10.5.0` rejects without one.
- `ip nhrp map <address> <NBMA address>` and `ip nhrp map ... local`, which no example of the
  corpus shows and whose `local` form the corpus does not explain, and the event socket
  (`nhrp event socket`), which the corpus names without saying what it does.
- NHRP for IPv6 (`ipv6 nhrp ...`), which has no `clicmd`.
- The `no link-detect` and `description` lines of the sample configurations, which the corpus
  does not explain.

## Daemons

| Daemon | When |
|--------|------|
| `zebra` | Always: *nhrpd* redistributes the NHRP routes to it |
| `nhrpd` | Always |

The routing protocol runs the daemon its own pack names. Anything beyond this table needs an
explicit justification.

## Vocabulary

Use these terms with exactly these meanings, in config comments and in what is said about the
configuration.

| Term | Means | Not |
|------|-------|-----|
| NBMA network | The Non-Broadcast, Multiple Access network NHRP routes traffic over, where each node has its NBMA address; the tunnel interfaces with one network-id are one logical NBMA network | underlay, transport |
| NBMA address | The address of a node on the NBMA network, by which the other nodes reach it: the `nbma` of `ip nhrp nhs` for a hub | public IP, tunnel address |
| tunnel address | The address of the tunnel interface, the protocol address NHRP maps to an NBMA address | NBMA address |
| hub | The NHS (Next Hop Server), which keeps track of every registered spoke | server, concentrator |
| spoke | The NHC (Next Hop Client), which registers its address with the hubs | client router, branch |
| registration | The NHRP registration request by which a spoke registers its address with a hub, which keeps track of it | |
| shortcut tunnel | A spoke-to-spoke tunnel by which two spokes talk directly, without going through the hub | direct tunnel, phase 3 |
| Traffic Indication | The NHRP message by which a hub triggers the creation of a shortcut tunnel | redirect |
| network-id | The local ID that enables NHRP on an interface and names its NBMA network on this router | NHRP domain on the wire |

## Required Facts

An identity fact is never guessed; an operational preference may take a default. A fact the
request, or a file already read, gives is not asked.

### Always Ask

Each of these blocks the build while missing.

| Missing | Question | Why |
|---------|----------|-----|
| Role | Is this router a hub (NHS) or a spoke (NHC) of the DMVPN? | A hub and a spoke carry different NHRP lines |
| Tunnel interface | Which GRE tunnel interface of the host carries NHRP? | NHRP is enabled per interface, and FRR does not create the tunnel |
| NBMA interface | Which interface of this router reaches the NBMA network? | On `frr:10.5.0`, `tunnel source` binds the tunnel to it, and a tunnel with no link device and no `tunnel source` has no NBMA address and registers with no hub |
| Hub NBMA addresses | For a spoke: which NBMA address does each of its hubs have? | `ip nhrp nhs ... nbma` cannot be written without it |

### Ask When the Request Implies It

| Missing | Question |
|---------|----------|
| Routing protocol | The request names none and no file read carries one: which routing protocol advertises the routes over the tunnels? |
| Hub tunnel addresses | For a spoke whose request asks for the hub's tunnel address in NHRP (or names the hub by FQDN, which the dynamic form does not take), or whose routing protocol peers with the hub and does not already ask: which tunnel address does each hub have? |
| Tunnel subnet | For a hub: which subnet holds the tunnel addresses, the one the routing protocol of the hub carries in `network`? |
| Spoke-to-spoke | Do spokes talk to each other directly through shortcut tunnels, or only through the hub? |
| NFLOG group | For a hub with shortcut tunnels: which NFLOG group does the iptables rule of the host send the spoke-to-spoke traffic to? |
| IPsec profile | The request asks for IPsec and names no profile: which strongSwan connection protects `<tunnel>`? |
| Dynamic address | For a spoke: does its address change over time (a dynamic address, which this pack reads as the NBMA address)? |
| Holdtime | Which NHRP holdtime does `<tunnel>` use, between 1 and 65000 seconds? |
| Several NBMA networks | The router has more than one NHRP interface: are they one NBMA network, or each its own? |

### Warn, Never Ask

Missing, these do not block: the configuration carries the warning that `doctrine.md` gives for
each, and no invented value.

- IPsec protection of the tunnel
- The GRE tunnel, which FRR does not create
- The iptables NFLOG rule of a hub with shortcut tunnels

### Never Ask

- FRR version: `frr version` is never written
- The host routes to the other nodes: *nhrpd* creates them

### May Be Filled In

- The `network-id`, `1` on a router with one NBMA network: the ID is local only and not sent to
  other NHRP nodes, so it names nothing another router knows.

A value with operational effect (the holdtime) is never filled in: without one in the request,
its line is not written and the FRR default holds.

### Question Form

One question per item, direct, with the reason attached.

```
Which interface of this router reaches the NBMA network?
why: on `frr:10.5.0`, `tunnel source` binds the tunnel to it; a GRE tunnel created with no link
device and without `tunnel source` has no NBMA address, and the spoke registers with no hub.
```

Never ask in bulk ("send me the network details").

## Examples

Canonical shapes of `frr.conf`, one file each under `references/nhrp/examples/`. Read the one
closest to the request; copy its structure, never its values.

| File | Shape |
|------|-------|
| `references/nhrp/examples/nhrp-hub.md` | Hub of spokes that talk directly through shortcut tunnels: Traffic Indications by NFLOG, iBGP to the spokes redistributing the NHRP routes |
| `references/nhrp/examples/nhrp-spoke.md` | Spoke registering with one hub via `ip nhrp nhs dynamic`, with shortcut tunnels and an iBGP session to the hub's tunnel address |
| `references/nhrp/examples/nhrp-ipsec-spoke.md` | Spoke whose tunnel strongSwan protects, reaching the other spokes only through the hub |
| `references/nhrp/examples/nhrp-dual-hub-spoke.md` | Spoke registering with two hubs it knows by tunnel and NBMA address, with the holdtime the request gives |
| `references/nhrp/examples/nhrp-dynamic-nbma-spoke.md` | Spoke whose NBMA address changes over time, asking for NHRP authentication |

## Verification Commands

What an operator runs to verify the configuration.

```
vtysh -c "show ip nhrp nhs"
vtysh -c "show ip nhrp cache"
vtysh -c "show ip nhrp opennhrp"
vtysh -c "show dmvpn"
vtysh -c "show ip route nhrp"
vtysh -c "show interface <tunnel>"
```
