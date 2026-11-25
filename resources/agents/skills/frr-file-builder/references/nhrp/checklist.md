# NHRP Checklist

Answer every item against the artifact as it stands: met, not applicable with a reason, or
violated.

## Security

| # | Check | Source |
|---|-------|--------|
| 1 | Every tunnel the plan protects with IPsec has `tunnel protection vici profile <profile>` with the strongSwan warning above it, and every other NHRP tunnel has the no-IPsec warning | nhrpd › Integration with IKE; nhrpd › IPSec configuration example; nhrpd › Spoke1 configuration |
| 2 | No `ip nhrp authentication` line: each tunnel the plan authenticates has the left-out warning | nhrpd › Configuring NHRP |
| 3 | No secret appears in the artifact | nhrpd › Configuring NHRP |
| 4 | `ip nhrp network-id` appears only on the tunnel interfaces the plan names | nhrpd › Configuring NHRP |
| 5 | `daemons` enables `zebra`, `nhrpd` and the daemons the routing protocol's pack names, and any other daemon only with a justification in the plan | ospfd › Multi-instance Support; nhrpd › Routing Design |

## Performance

| # | Check | Source |
|---|-------|--------|
| 6 | `ip nhrp shortcut` appears only on spokes the plan gives spoke-to-spoke traffic | nhrpd › Configuring NHRP |
| 7 | `ip nhrp redirect` and `nhrp nflog-group` appear only on hubs the plan gives spoke-to-spoke traffic, with the NFLOG group the request gives and the iptables warning above `nhrp nflog-group` | nhrpd › Hub Functionality |
| 8 | `ip nhrp registration no-unique` appears only on spokes whose request says they have a dynamic address that could change over time | nhrpd › Configuring NHRP |
| 9 | `ip nhrp holdtime` appears only with a value the request gives, with a `!` comment stating its effect | nhrpd › Configuring NHRP |

## Integrity

| # | Check | Source |
|---|-------|--------|
| 10 | Every NHRP interface has `tunnel source` with the interface that reaches the NBMA network | nhrpd › HUB configuration example; nhrpd › Spoke1 configuration |
| 11 | A spoke has one `ip nhrp nhs` per hub of the plan, none with `priority`; a hub has none | nhrpd › NHRP; nhrpd › Configuring NHRP |
| 12 | Every `ip address` of an NHRP interface is a host prefix, `/32` | nhrpd › Routing Design |
| 13 | The warning that FRR does not create the GRE tunnel stands above the `interface` block of every NHRP tunnel | nhrpd › Routing Design |
| 14 | The plan names the routing protocol over the tunnels, and on a hub that protocol carries `network <tunnel subnet>`, with the RIB warning of its pack, and `redistribute nhrp` | nhrpd › Routing Design |
