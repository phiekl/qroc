<!--
SPDX-FileCopyrightText: 2026 Philip Eklöf

SPDX-License-Identifier: MIT
-->

# The `qroc` command

This is the program that runs on the computer. The [manual](../../doc/manual.md)
tells how to use it, and the [README](../../README.md) how to install it.

## Sessions and connections

The program that owns the terminal starts a new process for each session, and
that process starts another one for the network. Each transfer uses a new
connection to the relay. A separate connection stays open for the whole session
and lets either device tell the other when it leaves. If the connection for a
file transfer fails, the network process stays until the session process has
used the other one to tell the phone.

If the relay closes the room or the network fails while `qroc` waits for a
transfer, it joins the same room again. It gives up after two minutes. The
[protocol](../../doc/protocol.md#session-notifications) gives the connection for
the session four minutes.

## Process isolation

The session process gets the open directory for what it receives, or the open
files to send with the sizes from the review. With `--text` it gets the message
over a socket. When it has chosen a working relay, and before it makes the age
key, it gives up network access and the ability to start programs. It can only
create, write and remove files in the session directory, and it can't open any
other files to send. The directory has mode `0700` and the files `0600`.

The network process can make TCP connections, but can't access the session
directory and gets none of the files. It receives the addresses and the password
of the relay and one transfer code at a time through a pipe. For each file
transfer and session connection it gets the name of the room and a passphrase
for croc's encryption. It also gets one end of a local socket for the session
connection, and only forwards what is sent there. It never gets the age private
key, the shared secret of the session or the keys for its notifications. Closing
the pipe cancels the transfer.

Landlock restricts as much as the kernel supports. It needs Linux 6.7 to
restrict TCP connections and 6.12 to restrict signals. The session screen shows
**No Landlock** if it isn't available. Before Linux 5.11, both processes also
inherit files that the shell has left open, and there is no warning about that.
