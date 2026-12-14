# CUPS rights

## 🔑 CUPS rights

skra talks to CUPS over the local socket `/run/cups/cups.sock`, never over TCP.
Every request carries `Authorization: PeerCred <user>` and
`requesting-user-name <user>`. CUPS reads your user from the connection and
grants admin operations to members of `wheel` (or `lpadmin` or `sys` on other
distributions) without a password, and the YubiKey step in a CUPS web login
never comes into play.

The log-level switch is the one exception. It writes `cupsd.conf`, and CUPS
takes peer credentials for such a write from root alone, so for any other
user it asks for the login password. skra sends it once, with
`Authorization: Basic` on that one request over the local socket, and CUPS
checks it through PAM and the user against its `SystemGroup`. skra writes the
password nowhere: not to the action log, which records the old and the new
level, not to its own log, and not into any page or answer. It forgets the
password when the request is done. Running as root, skra asks for none.

The service adds no new rights: any program running as you can send the same
requests with `lpadmin` today. It adds a new door, and the door is guarded:

- It listens on `127.0.0.1` or `localhost` and refuses any other host in
  `listen`. Under socket activation it refuses to start on a socket that is
  not TCP on `127.0.0.1`, so a unit edited to `ListenStream=7631` fails
  instead of serving the network.
- Every request needs a `Host` of `127.0.0.1` or `localhost` with the port
  skra listens on (`7631` unless you change it), which stops DNS rebinding.
- Every request that changes something also needs the token in the
  `X-Skra-Token` header, and an `Origin` that is absent or the page's own.
  Anything else gets `403`. The token is 32 random bytes in `token` in the
  state directory, mode `0600`, so a page left open across an idle exit
  keeps working. skra refuses to start when that file is empty, short or
  open to the group or others; delete it, and the next start makes a new
  one.
- Another site may link to the tabs and do nothing else: any other
  request the browser marks as coming from another site gets `403`.
- No other page may frame skrá, and a page loads no script but skra's own
  (`Content-Security-Policy`).
