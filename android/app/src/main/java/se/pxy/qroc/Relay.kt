// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import java.net.Inet4Address
import java.net.Inet6Address
import java.net.InetAddress

private const val DEFAULT_PORT = 9009

/** The invitation and the public list both include the relay port. */
data class Relay(val host: String, val port: Int) {
    override fun toString() = join(host, port)

    /**
     * Returns the first IPv4 address and the first IPv6 address among
     * [addresses] with the port added, which is what the helper takes.
     */
    fun endpoints(addresses: List<InetAddress>): List<String> = listOfNotNull(
        addresses.firstOrNull { it is Inet4Address },
        addresses.firstOrNull { it is Inet6Address },
    ).map { join(it.hostAddress!!, port) }

    fun matches(other: Relay): Boolean =
        port == other.port && host.equals(other.host, ignoreCase = true)

    fun listedIn(relays: List<Relay>): Relay? = relays.firstOrNull(::matches)

    companion object {
        private val address = Regex("""[A-Z0-9._:\[\]-]{1,260}""")

        /** The receiver always includes the port and uppercases the address. */
        fun fromQR(text: String): Relay? {
            if (!address.matches(text)) return null
            return parse(text)?.takeIf { it.toString() == text }
        }

        /** Returns null if [text] isn't a host with an optional port. */
        fun parse(text: String): Relay? {
            val match = PATTERN.matchEntire(text.trim()) ?: return null
            val (bracketed, bare, plain, digits) = match.destructured
            val port = if (digits.isEmpty()) DEFAULT_PORT else digits.toInt()
            if (port !in 1..65535) return null
            return Relay(bracketed + bare + plain, port)
        }

        // An IPv6 address in brackets, one without them, which can't have a
        // port, or anything else.
        private val PATTERN = Regex(
            """(?:\[([0-9A-Fa-f:.]+)\]|([0-9A-Fa-f.]*:[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*)|([^\s:/?#@\\\[\]]+))(?::(\d{1,5}))?""",
        )

        private fun join(host: String, port: Int) =
            if (':' in host) "[$host]:$port" else "$host:$port"
    }
}

/** Tells if an app may need a permission to connect to [address]. */
fun isLocal(address: InetAddress): Boolean {
    val (first, second) = address.address.map { it.toInt() and 0xff }
    return address.isSiteLocalAddress || address.isLinkLocalAddress ||
        address is Inet4Address && first == 100 && second in 64..127 ||
        address is Inet6Address && first and 0xfe == 0xfc
}

/** Tells if [address] can be that of a public relay. */
fun isPublic(address: InetAddress): Boolean = !isLocal(address) && !address.isLoopbackAddress &&
    !address.isAnyLocalAddress && !address.isMulticastAddress
