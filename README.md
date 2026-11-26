# mikrotik-gNMI

A gNMI server for RouterOS. One agent runs in a [RouterOS container](https://help.mikrotik.com/docs/display/ROS/Container) and answers for many devices. It serves gNMI over TLS and translates each request into calls to the REST API of the device the request names.

It covers the parts of OpenConfig that map directly onto RouterOS. Anything that needs a complicated translation between the two (firewall, for example) is left out for now. Bridge VLANs and spanning tree are read-only.

## What it exposes

Read-only unless the last column says otherwise.

| OpenConfig path | RouterOS REST | Writable |
|---|---|---|
| `/system/state` (hostname, software-version, boot-time, up-time, current-datetime) | `system/identity`, `system/resource`, `system/clock` | `config/hostname` |
| `/system/clock` (timezone-name) | `system/clock` | `config/timezone-name` |
| `/system/memory/state` (physical, used, free) | `system/resource` | |
| `/system/cpus/cpu[index]` (`ALL` and one entry per core: total, hardware-interrupt) | `system/resource`, `system/resource/cpu` | |
| `/system/mount-points/mount-point[name]` (flash and mounted disks: size, available, utilized, read-only) | `system/resource`, `disk` | |
| `/system/ntp` (enabled, servers, stratum and offset of the synchronised server) | `system/ntp/client` | `config/enabled`; `servers/server[address]` create and delete |
| `/system/dns/servers` | `ip/dns` | `server[address]` create and delete |
| `/system/dns/host-entries/host-entry[hostname]` (ipv4-address, ipv6-address, alias) | `ip/dns/static` | yes, including create and delete |
| `/system/logging/remote-servers/remote-server[host]` (host, remote-port, source-address) | `system/logging/action`, `system/logging` | |
| `/system/aaa/authentication/users/user` (username, role) | `user` | |
| `/components/component[name=chassis]` (description, model-name, mfg-name, part-no, serial-no, firmware-version, software-version) | `system/resource`, `system/routerboard` | |
| `/components/component[name]` for sensors, fans and power supplies | `system/health` | |
| `/interfaces/interface` (name, type, description, enabled, mtu, admin-status, oper-status, counters, last-change, interface-transitions) | `interface`, `interface/ethernet`, `system/clock` | `description`, `enabled`, `mtu` |
| `.../ethernet` (mac-address, auto-negotiate, port-speed, duplex-mode, error counters, aggregate-id) | `interface/ethernet`, `interface/bonding` | |
| `.../aggregation` (lag-type, min-links, member) | `interface/bonding` | |
| `.../routed-vlan` (vlan, and `parent-interface`, which is not in OpenConfig) | `interface/vlan` | create and delete of VLAN interfaces |
| `.../subinterfaces/subinterface[index=0]/ipv4`, `ipv6` (addresses, neighbors) | `ip/address`, `ipv6/address`, `ip/arp`, `ipv6/neighbor` | address `config/ip` and `config/prefix-length`, create and delete |
| `/lldp/interfaces/interface[name]/neighbors/neighbor[id]` | `ip/neighbor` | |
| `/network-instances/network-instance[name]` (type, description, interfaces). VRFs are `L3VRF`, bridges are `L2VSI` | `ip/vrf`, `interface/bridge`, `interface/bridge/port` | |
| `.../network-instance[name=<bridge>]/vlans/vlan[vlan-id]` (vlan-id, status, members/member[interface]) | `interface/bridge`, `interface/bridge/vlan` | |
| `/interfaces/interface[name]/ethernet/switched-vlan/state`, `.../aggregation/switched-vlan/state` (interface-mode, native-vlan, access-vlan, trunk-vlans) | `interface/bridge/port`, `interface/bridge/vlan`, `interface` | |
| `/stp` (global enabled-protocol, `rstp/state` bridge leaves, `rstp/interfaces/interface[name]/state` per port) | `interface/bridge`, `interface/bridge/port`, `interface/bridge/monitor` | |
| `.../protocols/protocol[identifier=STATIC][name=STATIC]/static-routes` | `ip/route`, `ipv6/route` | next hops create and delete, `static/config/description` |
| `.../protocols/protocol[identifier=BGP][name=BGP]/bgp` (global as and router-id, neighbour state) | `routing/bgp/connection`, `routing/bgp/session` | |
| `/certificates/certificate[name]/state` (custom tree: name, common-name, subject-alt-names, issuer, not-before, not-after, days-remaining, expired, fingerprint, trusted, private-key, key-type, key-size, ca) | `certificate`, `system/clock` | |
| `.../afts` (ipv4-unicast, ipv6-unicast, next-hop-groups, next-hops) | `ip/route`, `ipv6/route` | |

A resource the device does not have, such as a package that is not installed, reads as empty. A root Get still answers.

## RPCs

### gNMI

- **Capabilities**, which needs no credentials.
- **Get**, with any path in the table, a parent container, or `/` for everything. List keys filter (`interface[name=ether1]`), and a missing key or `*` selects every entry. `type` CONFIG or STATE limits the result to `config` or `state` leaves. The agent fetches the REST resources a Get needs in parallel, six at a time.
- **Set**. The agent checks every operation in the request before it writes anything, then applies the deletes, then the replaces and updates, in request order. Writes to the same RouterOS record go out as one call. RouterOS has no transaction across calls, so a failure while writing is not rolled back.
  - **Replace is handled as update.** Leaves the request leaves out are not removed or reset. A replace of a DNS leaf-list does replace the list, because that is the leaf's value.
  - **Create** of a list entry is a Set of its leaves. An address needs `config/ip` and `config/prefix-length`; a VLAN interface needs `config/name`, `config/type`, `routed-vlan/config/vlan` and `routed-vlan/config/parent-interface`; a static next hop needs `config/next-hop` or `interface-ref/config/interface`. The leaves of one entry can come in any order in one request, and an entry is checked as a whole after every update is planned. A request that gives only some of the required leaves of a new entry is refused. Setting an entry to what it already is changes nothing.
  - **Delete** works on a whole DNS host entry and on its `ipv4-address`, `ipv6-address` and `alias` leaf-lists, on an NTP or DNS `server[address]`, on an `address[ip]`, on a VLAN `interface[name]`, on a static `next-hop[index]` and on a whole `static[prefix]`. A delete and a create of the same entry in one request work, because deletes are planned first. Deleting something that does not exist succeeds and changes nothing, as gNMI requires. Any other delete is refused with `InvalidArgument`.
  - Wildcards are not allowed in a Set path, and every list key is required.
  - Changes that could cut the agent off from the device are refused; see [Safety guards](#safety-guards).
- **Subscribe**, in ONCE, POLL and STREAM mode. STREAM supports SAMPLE, TARGET_DEFINED (which samples) and ON_CHANGE. Each sample is a set of REST calls, so `sample_interval` and `heartbeat_interval` must be at least 5 seconds. The default `sample_interval` is 10 seconds.
  - **ON_CHANGE is sampled, not pushed.** RouterOS REST cannot push changes, so the agent samples the subscribed paths every `GNMI_ONCHANGE_INTERVAL` (default 10 seconds) and compares each leaf with the last value it sent. It sends all current values first, then `sync_response`, then only leaves whose value changed, and a `delete` for each path that was present and is gone. A change that reverts between two samples is not seen. Counters and uptime-like leaves change on every sample, so subscribe to state leaves such as `oper-status` rather than `counters`. `sample_interval` is ignored for ON_CHANGE. ON_CHANGE in a ONCE or POLL subscription is refused with `InvalidArgument`.
  - **A keyed path that matches nothing is an empty set** in an ON_CHANGE or `suppress_redundant` subscription. The stream stays open, and the entry is sent as an update when it appears. A SAMPLE subscription without `suppress_redundant` ends the stream with `NotFound`, as before.
  - **`suppress_redundant`** makes a SAMPLE or TARGET_DEFINED subscription behave the same way: unchanged leaves are not resent.
  - **`heartbeat_interval`**, when set, resends every current value of that subscription at that period even if nothing changed.
  - **`updates_only`** skips the initial values. The agent still takes a first sample so that later changes are detected.
  - An error while sampling ends the stream.

Encodings: JSON_IETF, JSON and PROTO. JSON_IETF follows RFC 7951: 64-bit integers and decimal64 values are strings, and identities carry their module (`"iana-if-type:ethernetCsmacd"`). PROTO sends decimal64 and ieeefloat32 values as `double_val` and leaf-lists as `leaflist_val`.

To set a leaf-list with gnmic, use `--update 'path:::json:::["a","b"]'`. gnmic's `--update-value` flag splits its argument on commas and drops the brackets.

### gNOI System

gNOI requests carry no target, so the device goes in the gRPC metadata key `target`, next to `username` and `password`. The same domain, allow list and credential rules apply as for gNMI. gnoic cannot set extra metadata; [grpcurl](https://github.com/fullstorydev/grpcurl) can:

```sh
grpcurl -import-path <dir with github.com/openconfig/gnoi> -proto github.com/openconfig/gnoi/system/system.proto \
    -H 'username: alice' -H 'password: <password>' -H 'target: switch1' \
    -d '{"destination":"192.0.2.1","count":3}' gnmi.example.com:9339 gnoi.system.System/Ping
```

| RPC | RouterOS | Notes |
|---|---|---|
| Ping | `/ping` | Needs the `test` policy. RouterOS answers when every packet is done, so the replies arrive together, followed by the summary. Default 5 packets, at most 100. Continuous ping (`count -1`) and intervals under 10 ms are refused. `size` excludes headers, as in gNOI; the agent adds 28 (IPv4) or 48 (IPv6) for RouterOS. `wait` is ignored. |
| Traceroute | `/tool/traceroute` | Needs the `test` policy. One probe per hop, ICMP or UDP. Hops that do not answer have state `NONE`. TCP probes, `initial_ttl` above 1 and `do_not_fragment` are refused. |
| Time | `/system/clock` | The device's clock. |
| Reboot | `/system/reboot` | Needs the `reboot` policy. Only an immediate `COLD` reboot of the whole device. A delay, another method, or a subcomponent is refused. If the device drops the connection before it answers, the agent returns `Unknown`, because it cannot tell whether the reboot started. |

Every other System RPC returns `Unimplemented`.

### How values are mapped

- RouterOS has no subinterfaces in the OpenConfig sense. Every address and neighbour is reported on `subinterface[index=0]` of the interface it is configured on, including VLAN interfaces.
- `type` maps the RouterOS interface type to an `iana-if-type` identity (`ether` is `ethernetCsmacd`, `vlan` is `l2vlan`, `wifi` and `cap` are `ieee80211`, `bond` is `ieee8023adLag`). Unknown types are `other`; see [Interface types](#interface-types).
- `oper-status` is `UP` when the interface is running and not disabled. `admin-status` follows `disabled`.
- `config/mtu` is the configured MTU. `state/mtu` is `actual-mtu`.
- The counters in `interface` leave out a counter that is zero, and those read as 0. The counters in `interface/ethernet` depend on the switch chip, so an ethernet counter appears only when the port reports it. `in-unicast-pkts` is `rx-unicast` where the chip has it, otherwise received packets minus broadcast and multicast.
- `ethernet` `port-speed` and `duplex-mode` are the configured values, which RouterOS has only when auto-negotiation is off. With auto-negotiation on, only `auto-negotiate` is reported. Negotiated speed is not reported.
- A VLAN interface reports its VLAN ID in `routed-vlan`, and its parent in `routed-vlan/config|state/parent-interface`, a leaf that is not in the OpenConfig YANG.
- `aggregation` `lag-type` is `LACP` for `802.3ad` and `STATIC` for every other bonding mode. Each member port reports its bond in `ethernet/state/aggregate-id`.
- `boot-time` and BGP `last-established` are the agent's clock minus the device's uptime, rounded to a second.
- Mount point sizes are in megabytes of 10^6 bytes, as `openconfig-system` defines them.
- NTP `stratum` and `offset` appear only on the server the clock is synchronised to. RouterOS reports the offset in milliseconds; OpenConfig wants nanoseconds.
- Remote logging servers are the `remote` actions that at least one enabled logging rule uses.
- Health sensors become components. A `*-temperature` sensor is a `SENSOR` with `temperature/instant`. `fanN-speed` is a `FAN` with `fan/state/speed`. `psuN-state` is a `POWER_SUPPLY` whose `oper-status` is `ACTIVE` when RouterOS says `ok` and `INACTIVE` otherwise. `psuN-voltage` and `psuN-current` become that supply's `output-voltage` and `output-current`, and a board `voltage` sensor becomes `input-voltage` of a `POWER_SUPPLY` named `power-input`. None of the tested devices report these voltages, so those three mappings are untested. PoE readings and `fan-state` have no OpenConfig leaf.
- `/lldp` lists every neighbour in `ip/neighbor`, whether MNDP, LLDP or CDP found it. OpenConfig has only an LLDP model. The neighbour `id` is its MAC address. `system-description` is the neighbour's own description, or its platform, board and version.
- The RouterOS VRF `main` is the network instance `default`. Other VRFs are `L3VRF` instances.
- Protocols are named `protocol[identifier=STATIC][name=STATIC]` and `protocol[identifier=BGP][name=BGP]`, and appear only where they are used.
- A static route's next-hop `index` is the index in its comment marker (see [Static route writes](#static-route-writes)), otherwise its RouterOS id without `*`. A blackhole route has next hop `DROP`, and a route through an interface has `LOCAL_LINK` with the interface in `interface-ref`. `preference` is the RouterOS distance.
- BGP neighbours come from sessions, joined to their connection for description and VRF. A connection with one remote address and no session is `IDLE`. A connection with a remote address range is a listener, not a neighbour. `prefixes/received` is RouterOS `prefix-count`, reported under the session's address family (see [BGP address families](#bgp-address-families)).
- The forwarding table (`afts`) is simplified. Each active route has a next-hop group whose id is the route's RouterOS id, with one next hop per gateway. Inactive routes are left out. `origin-protocol` is set for BGP, static, connected, OSPF and RIP routes, and left out for others such as DHCP.
- Static DNS: a host entry collects the enabled A and AAAA records of a name, and CNAME records pointing at it as aliases. Setting a leaf-list makes the records match it: missing records are added, extra ones removed. Disabled records, dynamic records, regexp records and other types are not read or changed.

- Addresses RouterOS assigned itself (`dynamic`, for example from DHCP) are reported under `state` only. They have no `config/ip` or `config/prefix-length`, because they are not configuration.

### Safety guards

The agent manages the device over the network, so some changes would cut it off. The model asks the device client for the protected addresses once per Set, and only when a guarded change is planned:

- the addresses the target name resolves to, and
- the address the device sees the agent at. The agent finds it with a UDP "dial" to the target that sends no packet. It is a best effort and is left out when the system cannot tell.

If the lookup fails, the guarded change is refused. The guards are checked while planning, so a refused Set changes nothing.

- An address create, prefix-length change or delete is refused when the address is a protected address, or when its subnet (old or new prefix length) contains one. The connected route of that subnet can be the way the device and the agent reach each other, even when the target name resolves to an address on another interface.
- A VLAN interface delete is refused when any address on it is refused by the rule above.
- A static route create or delete in the `main` table is refused when its prefix contains a protected address. A default route always contains it, so default routes in `main` cannot be changed through the agent. This is conservative. Routes in other VRFs are not checked, because the agent's traffic does not use them.

NTP and DNS server lists have no guard: the agent uses neither the device's resolver nor its clock.

Dynamic addresses cannot be changed or deleted. Only VLAN interfaces can be deleted; deleting any other type is refused.

### Server lists

`/system/ntp/servers/server[address]` and `/system/dns/servers/server[address]` edit the comma list `servers` of `system/ntp/client` and `ip/dns`. Setting `config/address` adds the address at the end if it is not already there. Deleting the entry removes it, and deleting one that is not there succeeds. Several edits in one request go out as one `set` call. NTP accepts an IP address or a host name; DNS accepts only IP addresses. A DNS server in `dynamic-servers` (learned, for example, from DHCP) is listed but cannot be deleted. `dynamic-servers` is never written.

### Address and VLAN interface writes

Addresses are only on `subinterface[index=0]`, and the interface must exist. A new address needs both `config/ip` and `config/prefix-length`. Setting a different `prefix-length` on an existing static address changes it in place.

A RouterOS VLAN interface is a top-level `interface` of type `l2vlan`, with its VLAN ID and parent under `routed-vlan`. This keeps one RouterOS object at one path; the OpenConfig shape of a tagged subinterface on the parent would need an invented name and would show the same object twice. A new VLAN interface needs all four leaves (`config/name`, `config/type` set to `l2vlan`, `routed-vlan/config/vlan` from 1 to 4094, `routed-vlan/config/parent-interface` naming an existing interface). An existing VLAN interface keeps its VLAN ID and parent: setting other values is refused, so delete it and create it again. `description`, `enabled` and `mtu` of a new VLAN interface are set in a later request. Addresses on a VLAN interface created in the same request are allowed.

### Static route writes

RouterOS numbers routes itself, and OpenConfig keys a next hop by an index the client chooses. The agent stores the index in the route's comment as a leading marker, `[nh=<index>]`, followed by the description if there is one. The comment is the only free-form field on a route, and it survives export and backup. On read, a comment that starts with the marker gives the index and the rest is the description; any other comment is the description and the index is the RouterOS id without `*`. A marker anywhere else in a comment is not read.

- The index is 1 to 32 letters, digits, `-` or `_`, and must be unique among the static routes of the same prefix and table, including the ids of unmarked routes.
- `config/next-hop` is an address of the prefix's family or `DROP` (a blackhole). `interface-ref/config/interface` adds `%<interface>` to the gateway, or is the whole gateway when there is no address. `config/preference` is the distance, 1 to 255.
- The network instance `default` is the `main` table; any other name must be an existing VRF and is written as `routing-table`.
- An existing next hop is never changed. The same values change nothing; other values are refused with a message to delete it and create it again.
- `static[prefix]/config/description` sets the description of every static route of the prefix and keeps each marker. A description cannot start with `[nh=` on an unmarked route.
- Deleting `next-hop[index]` removes that route. Deleting `static[prefix]` removes every static route of that prefix in the table.
- Only static routes that are not dynamic are read or changed.

### Link flaps

- `state/last-change` is the later of RouterOS `last-link-up-time` and `last-link-down-time`, in nanoseconds since the Unix epoch. RouterOS prints these in the device's local time, so the agent applies `gmt-offset` from `system/clock`. The leaf is left out when the interface has neither time or the device has no clock row.
- `state/counters/interface-transitions` counts changes to or from UP, so a flap from UP to DOWN and back counts 2 (this is the `openconfig-interfaces` definition). RouterOS has only `link-downs`, which counts the DOWN half. The agent reports `2 * link-downs`, plus 1 while the interface is running and not disabled. Every down follows an up, and the up still in effect has no down yet. This is derived, not read from the device, and it assumes the first up after boot counts as a change. The counter resets at reboot, as RouterOS does. `carrier-transitions` and `link-transitions` are not provided.

### Interface types

Mapped, beyond the types in the list above: `veth`, `vrrp` and `vxlan` are `propVirtual`, `lte` is `wwanPP`, `ovpn`, `l2tp`, `sstp` and `pptp` (`-in` and `-out`) are `ppp`, and `gre`, `gre6`, `ipip`, `eoip` and `wireguard` are `tunnel`. These types stay `other` because `iana-if-type` has no clearly fitting identity or they are untested: every RouterOS type not named in this section, for example `vpls`, `6to4`, `mesh`, `pwr-line`, `traffic-gen`. On the tested devices (a router, a switch with bonds, an access point) every interface has a mapped type and none reads `other`. Before this mapping, `bond` (the type name RouterOS 7 uses), `cap` and `veth` read `other`.

### BGP address families

A session's address family is what both ends announce (`local.afi` and `remote.afi`). If exactly `ip` is common, the neighbour has an `IPV4_UNICAST` entry. If exactly `ipv6` is common, it has `IPV6_UNICAST`. In every other case the neighbour has no `afi-safi` entry and no `prefixes/received`: both families on one session, `vpnv4`, `l2vpn`, and a session that announces nothing. RouterOS has one `prefix-count` per session, so it cannot be split per family, and a wrong family is worse than none. An idle neighbour (configured, no session) has none either.

### Certificate inventory

`/certificates` is not an OpenConfig model, because OpenConfig has no certificate inventory, and gNSI certz is for rotation, not listing. It is a small custom tree with one list, `certificate[name]`, and `state` leaves only. `Capabilities` lists it as `mikrotik-certificate-inventory`, organization `mikrotik-gNMI`, so a client can tell it apart.

- `not-before` and `not-after` are nanoseconds since the epoch. RouterOS prints them without a zone, and the agent reads them in the device's `gmt-offset`. This could not be told apart from UTC on the tested devices, which were at offset 0 when checked, so a device with another offset is the case to watch. Both are left out when the device has no clock row.
- `days-remaining` is the whole days from the agent's clock to `not-after`, rounded down, so it is negative once expired. `expired` is derived from `not-after` the same way, and falls back to the RouterOS `expired` flag when there is no date.
- `private-key` says only whether the device holds a private key for the certificate. Key material is never read or returned.
- `ca` is true when RouterOS sets `authority`, or when the key usage has `key-cert-sign`. RouterOS leaves `authority` false on imported intermediate certificates.
- `key-size` is a string, because RouterOS gives a curve name such as `secp384r1` for EC keys. `subject-alt-names` keeps RouterOS's `DNS:` and `IP:` prefixes.

### Bridge VLANs
Read-only. Each RouterOS bridge is a network instance of type `L2VSI`, named after the bridge. A bridge named `default`, or named like a VRF, is left out so the VRF or the default instance keeps the name.
- A bridge with `vlan-filtering=no` is listed with its ports under `interfaces/interface`, but has no `vlans` list and its ports have no `switched-vlan` leaves, because RouterOS ignores VLAN tags there. The default instance has no VLAN table.
- On a filtering bridge, `vlans/vlan[vlan-id]` has one entry per id in the `vlan-ids` of the enabled `interface/bridge/vlan` rows (`20-25,30` is expanded to single ids; ids outside 1 to 4094 are dropped). `state/status` is always `ACTIVE`. `members/member[interface]` lists every port named in `tagged`, `untagged`, `current-tagged` or `current-untagged`, including dynamic (MVRP) membership and the bridge itself when it is named. A disabled VLAN row is ignored.
- The YANG list `members/member` has no key. A gNMI path needs one to tell entries apart, so the agent adds `interface` as a key: `member[interface=ether2]/state/interface`. The YANG shows `member/state/interface`, without the `interface-ref` container some other implementations use.
- `switched-vlan/state` is listed for Ethernet ports (`ethernet/`) and bonds (`aggregation/`) that belong to a filtering bridge. Other port types (wifi, veth) have no such container in OpenConfig and are not listed. A port is in TRUNK mode when it is tagged in at least one VLAN or has `frame-types=admit-only-vlan-tagged`, otherwise ACCESS. TRUNK: `trunk-vlans` holds the tagged ids as `N` or `N..M` strings (the YANG type is a union of an id and a range, and the agent always sends strings), and `native-vlan` is the `pvid` when the port is untagged in that VLAN or its `frame-types` admit untagged frames. ACCESS: `access-vlan` is the `pvid`.
### Spanning tree
Read-only, from RouterOS RSTP. OpenConfig has one tree for the device, so it is a summary of all bridges.
- `/stp/global/state/enabled-protocol` has `RSTP` if an enabled bridge has `protocol-mode=rstp`, and `MSTP` for `mstp`. Disabled bridges are ignored. Legacy `stp` and `none` are not listed.
- `/stp/rstp/interfaces/interface[name]/state` has one entry per port of an enabled RSTP bridge (the name is the interface, which is unique across bridges): `name`, `cost` (the in-use `actual-path-cost`), `port-priority`, `port-num`, `role`, `port-state`, `designated-cost`, `designated-bridge-priority` and `-address`, `designated-port-priority` and `-num`, `forward-transisitions` (spelled as in the YANG), and `counters/bpdu-sent` and `bpdu-received`. Ports of `mstp` and `none` bridges are not listed. `role` is ROOT, DESIGNATED, ALTERNATE or BACKUP and is left out for a port that has no role (disabled or inactive). `port-state` is DISABLED for a disabled or inactive port, otherwise FORWARDING, LEARNING or BLOCKING from the `forwarding` and `learning` flags. The YANG has no `edge-port`, `link-type` or per-port topology-change leaves, so those are not provided.
- `/stp/rstp/state` (`bridge-priority`, `max-age`, `forwarding-delay`, `hold-count`, `bridge-address`, `designated-root-priority`, `designated-root-address`, `root-port`, `root-cost`) is listed **only when exactly one enabled bridge runs RSTP**. With several, any one value would be a guess, so all of them are left out. Devices with extra bridges for containers or loopbacks therefore show only the per-port data. `hello-time`, `hold-time`, `topology-changes` and `last-topology-change` are not provided: RouterOS has no hello-time setting and prints the time of the last change as a duration, which would drift between samples.
- The port list of RouterOS already carries the monitor state, so port role and state are read live. Only the bridge-level root data needs `interface/bridge/monitor`. The monitor is a POST that costs the device more than a read, so the agent keeps its answer for `GNMI_MONITOR_TTL` (default 30 seconds) per device and caller. The caller's user name and a hash of the password are part of the key, so one user's answer never goes to another, and identical requests at the same moment share one call. With this, `/stp/rstp/state` can lag the device by up to 30 seconds. Set `GNMI_MONITOR_TTL=0` to turn the cache off.
To expose another leaf, add it in `internal/model`. Each leaf names its table, how its list keys come from a row, how its value is read, and for a writable leaf how a new value turns into RouterOS changes.

## How a request is handled

1. The client sends the device name in the request prefix (`Prefix.Target`), for example `switch1`.
2. The agent appends `TARGET_DOMAIN`, giving `switch1.example.com`, and resolves it.
3. Every address the name resolves to must be inside `ALLOW_CIDRS`. Otherwise the agent refuses with `PermissionDenied`. It connects to the address it checked, so a DNS change between the check and the connection has no effect.
4. The agent calls `https://switch1.example.com/rest/...` and verifies the device's certificate against that name.
5. The client's gNMI `username` and `password` metadata become the HTTP Basic credentials on that call. The agent keeps no accounts and no secrets. RouterOS decides what the user may do.

A target is a single host name: letters, digits and hyphens. A name with a dot, slash, colon or `@` is refused, so a client cannot point the agent outside `TARGET_DOMAIN`. Redirects are never followed.

| Situation | gRPC code |
|---|---|
| No `username` metadata | `Unauthenticated` |
| Device answers 401 | `Unauthenticated` |
| Device answers 403, or 500 `not allowed` or `not enough permissions` | `PermissionDenied` |
| Name resolves outside `ALLOW_CIDRS` | `PermissionDenied` |
| Missing or malformed target | `InvalidArgument` |
| Name does not resolve | `NotFound` |
| Device unreachable or certificate not valid | `Unavailable` |

Capabilities needs no credentials, because it does not contact a device.

## RouterOS requirements

Each device needs `www-ssl` enabled with a certificate that names the device, and a user for each person who calls the agent.

- The user's group needs the `read`, `rest-api` and **`api`** policies, plus `write` to use Set, `test` for gNOI Ping and Traceroute, and `reboot` for gNOI Reboot. A REST login also opens an internal API session. Without `api` the device answers `500 not allowed (9)`. A session that already exists keeps working for the inactivity timeout, so a missing `api` policy can look intermittent.
- `api` also lets that user log in to the binary API on port 8728. Restrict the user with `address=`, and restrict the `api` service with its own `address` list.
- A singleton resource such as `system/identity` cannot be changed with `PATCH`, which needs an item id and returns `400 missing or invalid resource identifier`. The client calls `POST system/identity/set` instead.
- RouterOS reports a missing policy as HTTP 500, not 403.

## Configuration

All settings are environment variables.

| Variable | Required | Meaning |
|---|---|---|
| `TARGET_DOMAIN` | yes | Appended to the target, for example `example.com`. |
| `ALLOW_CIDRS` | yes | Comma-separated networks the target must resolve into, for example `10.0.10.0/24`. |
| `TARGET_PORT` | no | REST port. Default `443`. |
| `ROUTEROS_CA_FILE` | no | PEM file with extra CA certificates for device certificates, for example a staging CA. The system roots stay trusted. |
| `GNMI_LISTEN` | no | Listen address. Default `:9339`. |
| `GNMI_ONCHANGE_INTERVAL` | no | How often an ON_CHANGE subscription samples the device, as a Go duration such as `30s`. Default `10s`. A value below `5s` stops the agent at start. |
| `GNMI_MONITOR_TTL` | no | How long the answer of a RouterOS `monitor` command (bridge root data under `/stp/rstp/state`) is reused for the same device and caller. Default `30s`. `0` turns the cache off. |
| `TLS_CERT`, `TLS_KEY` | no | PEM files for the gNMI server, or patterns with `*` such as `/le/fullchain*.pem`. Defaults `/certs/tls.crt` and `/certs/tls.key`. |
| `TLS_RELOAD_SECONDS` | no | How often to look for a newer certificate. Default `60`. |

## Audit log
The agent writes one line to standard output for every gNMI and gNOI call when it finishes, in `log/slog` text form:

```
time=... level=INFO msg=request user=alice peer=203.0.113.5:51234 target=switch1 rpc=/gnmi.gNMI/Set ops=update:/system/config/hostname code=OK duration=41ms
```

- `user` is the `username` metadata, empty when absent. `target` is `Prefix.Target` for gNMI and the `target` metadata for gNOI. `rpc` is the full method name. `code` is the gRPC status code name.
- `ops` lists the operations with their paths: `get:<path>`, `delete:<path>`, `replace:<path>`, `update:<path>`, and `subscribe:<mode>:<path>` (for STREAM, `<mode>` is `STREAM/<subscription mode>`). gNOI calls log no `ops`.
- A Subscribe also logs a `msg=start` line when its first message arrives, because a stream can last for days. The `msg=request` line follows when it ends.
- The log never contains the password, an `Update` value or a gNOI argument. Paths and other client-supplied text are quoted by slog, so a client cannot add lines.
- Failed attempts are logged too, including calls with missing credentials. A call that is refused by the allow list or rejected by the device shows its `code`.
- The log goes to standard output only. Collect it with the container's log driver or the RouterOS container `logging=yes`.

## TLS for the agent

The agent needs one certificate and private key to serve gNMI. Devices need none for the agent, because it only verifies their public certificates. The key must be an unencrypted PEM file. There is no plaintext mode, because gNMI sends the password in request metadata.

### Automatic renewal with certbot-multidevice

If the router's certificate comes from [mikrotik-certbot-multidevice](https://github.com/n4tash4/mikrotik-certbot-multidevice), the agent can read certbot's own files and follow renewals with no extra step. certbot never overwrites a certificate. It writes `fullchainN.pem` and `privkeyN.pem` with a higher `N` into `archive/<name>/`.

1. Mount that one lineage directory read-only into the agent container. Mount only this directory, not all of `/etc/letsencrypt`, which holds the keys of every device.
2. Set `TLS_CERT=/le/fullchain*.pem` and `TLS_KEY=/le/privkey*.pem`.

The agent serves the pair with the highest number that has both files. It looks for a newer pair every `TLS_RELOAD_SECONDS` (default 60), on the next new connection. If the newer files fail to load, it logs the error and keeps serving the current certificate. `fullchainN.pem` already holds the whole chain, which clients need.

The first renewal happens about 30 days before expiry. The container log shows `tls: serving ... valid until ...` at start and after each reload.

### Fixed files

A pattern without `*`, `?` or `[` names one file. The agent reloads it when its modification time changes, so replacing the files in place also works. The files must contain the full chain, leaf first. Let's Encrypt's current hierarchy needs two intermediates (`YE1`, then the cross-signed `Root YE`) so that clients holding only an ISRG root can verify it. If clients report `unable to get local issuer certificate`, the chain is incomplete.

RouterOS exports a private key only when you give a passphrase, and then encrypts it, so this route needs `openssl pkey -in x.key -passin pass:<passphrase> -out tls.key` on a workstation. Delete the encrypted export and the decrypted key afterwards. Prefer the certbot route above.

## Layout

| Path | Purpose |
|---|---|
| `cmd/gnmi-agent` | `main`: reads env, loads the TLS key pair, starts the server. |
| `internal/audit` | gRPC interceptors that write the audit log. |
| `internal/gnmisrv` | gNMI service, Subscribe, credential pass-through, error mapping. |
| `internal/model` | The OpenConfig to RouterOS mapping, path matching, value conversion and Set planning. |
| `internal/gnoisrv` | gNOI System: Ping, Traceroute, Time and Reboot. |
| `internal/routeros` | Target resolution, allow list, and the REST client. |
| `internal/tlsreload` | Serves the newest certificate pair and reloads it without a restart. |
| `rsc/` | Example RouterOS deploy script. |


## Build and test

```sh
go test ./...
./build.sh          # writes gnmi-arm64.tar and gnmi-arm32.tar (needs Docker Buildx and skopeo)
./build.sh arm32    # one architecture only
```

The image is `FROM scratch` with one static binary and a CA bundle, so the agent can verify device certificates. A scratch image has no trust store of its own. `arm64` is for the router and switches. `arm32` is `linux/arm/v5` (`GOARM=5`, soft-float) for the hAPs. Both are pure Go with `CGO_ENABLED=0`. The binary is about 12 MB.

## Try it from a workstation

With [gnmic](https://gnmic.openconfig.net):

```sh
gnmic -a gnmi.example.com:9339 -u alice -p '<password>' get --target switch1 --path /system/config/hostname
gnmic -a gnmi.example.com:9339 -u alice -p '<password>' get --target switch1 \
    --path '/interfaces/interface[name=ether1]/state/counters' --format flat
gnmic -a gnmi.example.com:9339 -u alice -p '<password>' set --target switch1 \
    --update-path '/interfaces/interface[name=ether2]/config/description' --update-value spare \
    --update-path '/interfaces/interface[name=ether2]/config/enabled' --update-value false
gnmic -a gnmi.example.com:9339 -u alice -p '<password>' subscribe --target switch1 \
    --mode stream --stream-mode sample --sample-interval 10s \
    --path '/interfaces/interface/state/counters/in-octets'
```

`alice` is a RouterOS user on `switch1`. The same name and password must work on each device you target.

## DNS

The agent resolves target names with the resolver you give the container (`dns=` in RouterOS). That resolver must know your device names. A wildcard DNS record makes every typo resolve to some address; the allow list then refuses it with `PermissionDenied` instead of `NotFound`.

## Network placement

Run the agent where it can reach the management network and where only management hosts can reach it. A RouterOS container sits on its own veth, so allow the veth in the firewall to the management subnet and nothing more. The agent sees every caller's password in memory, so keep it off untrusted networks.
