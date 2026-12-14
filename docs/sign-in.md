# 🔑 The sign-in

súðr knows a person by an account: a username, a display name, and two flags,
one that says whether the person is an admin and one that says whether the
person may come in at all. The session cookie holds the username, the epoch of
the account's sessions and the time the session runs out, and it is signed
with a key of the state directory. A session lasts fourteen days at most.
Every request reads the account again, so an account that is gone, switched
off or past the epoch of the cookie is refused at once.

A sign-out ends every session of the account, on every device. So does a new
password, except on the device the person set it on, and so does an admin who
switches the account off or sets its password. The profile asks for the
current password before it changes one, and counts a wrong one like a wrong
sign-in. An admin cannot switch off their own account or take their own admin
flag, so the house never loses its last admin by accident.

There are two doors. An OpenID Connect provider, Authelia or the like, names
the person, and the account is made on the first sign-in, unless another
account already holds that username: it is not taken over. The password of an
account is the second door, and it is the only one of an installation without
a provider, whose first account is made on a first-run page. The two may be
linked: the profile links the house's sign-in to the account.

The password door counts the wrong tries of every name that is typed, an
account or not, so that the waiting tells nothing about which names are real.
After five wrong passwords a name gets one try a minute. The count is
forgotten ten minutes after the last wrong try, and at a restart.

Every write carries a token in the header `X-Sudr-Token`, except the sign-in
and the first-run page, which come before a session. The answer of every
request carries a `Content-Security-Policy` that lets the page load nothing
but its own script and its own style. A request that the browser marks
as coming from another site is refused, unless it is a link that opens one of
the pages.
