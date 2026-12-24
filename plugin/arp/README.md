# ARP Plugin

This plugin manages IPs and announces them on the local network using ARP.

## Environment Variables

- `INTERFACE`: Name of the interface where LinK should add and remove IPs.
- `ARP_GRATUITOUS_COUNT`: Number of gratuitous ARP packets sent when an IP becomes ACTIVATED.
- `ARP_MANAGED_CIDR` optionally enables cleanup for one IPv4 network on `INTERFACE`.

### Cleaning up unmanaged addresses

Set `ARP_MANAGED_CIDR=10.20.0.0/16` only if that range is reserved for LinK.
**LinK can delete any address in this range that has no local ARP manager**,
including manually configured addresses. Keep the host's own IP outside the
range. Leave the variable unset or empty to disable cleanup.

After restoring saved endpoints, LinK checks the interface every minute.
Managers in any state protect their IP, even if its interface prefix length
differs from the endpoint configuration. Addresses outside the range are
unaffected. LinK defers removing a primary address while it has secondary
addresses because Linux can remove them together.

Use the network address with its prefix length. Invalid ranges, IPv6 ranges
and values with host bits set (such as `10.20.1.1/16`) prevent startup.

## JSON Configuration

| Name | Type   | Optional | Description                              |
| ---- | ------ | -------- | ---------------------------------------- |
| `ip` | string | no       | IP address to manage using CIDR notation |

### Example

```json
{
  "ip": "10.20.30.40/32"
}
```

## How do we bind the IPs?

To add an interface, LinK adds the IP to the configured interface and send an
unsolicited ARP request on the network (see [Gratuitous
ARP](https://wiki.wireshark.org/Gratuitous_ARP)).

This is the equivalent of:

```shell
ip addr add MY_IP dev MY_INTERFACE
arping -B -S MY_IP -I MY_INTERFACE
```

To unbind an IP, LinK removes it from the interface.

This is the equivalent of:

```shell
ip addr del MY_IP dev MY_INTERFACE
```
