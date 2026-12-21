package org.screenherd.player

import android.content.Context
import org.json.JSONArray
import java.io.File
import java.io.IOException
import java.io.RandomAccessFile
import java.net.HttpURLConnection
import java.net.URL
import java.security.MessageDigest

/** One file of a playlist, as the server describes it. */
data class MediaRef(
    val kind: String,   // video | image | audio
    val url: String,    // path on the server
    val sha256: String,
    val size: Long,
    val name: String,
    val seconds: Int,   // how long a picture stays
) {
    companion object {
        fun list(a: JSONArray?): List<MediaRef> {
            val out = ArrayList<MediaRef>()
            if (a == null) return out
            for (i in 0 until a.length()) {
                val o = a.optJSONObject(i) ?: continue
                val sha = o.optString("sha256")
                val url = o.optString("url")
                val size = o.optLong("size")
                // The hash becomes a file name, so it must be exactly a hash.
                if (!sha.matches(Regex("[0-9a-f]{64}")) || !url.startsWith("/") || size <= 0) continue
                out.add(MediaRef(o.optString("kind"), url, sha, size, o.optString("name"), o.optInt("seconds", 10).coerceIn(3, 3600)))
            }
            return out
        }
    }
}

/**
 * Library files kept on the device. A file is stored under its SHA-256, so it
 * is downloaded once however many playlists use it, and playback does not need
 * the network.
 */
class MediaCache(context: Context) {
    private val dir = File(context.filesDir, "media").apply { mkdirs() }
    private val pins = java.util.concurrent.ConcurrentHashMap<String, Set<String>>()

    /** Says which files [owner] is using, so that nobody else's clean-up removes them. */
    fun pin(owner: String, hashes: Set<String>) {
        if (hashes.isEmpty()) pins.remove(owner) else pins[owner] = hashes
    }

    private fun inUse(keep: Set<String>): Set<String> = pins.values.fold(keep) { acc, s -> acc + s }

    fun file(m: MediaRef) = File(dir, m.sha256)

    fun has(m: MediaRef): Boolean {
        val f = file(m)
        return f.isFile && f.length() == m.size
    }

    fun touch(m: MediaRef) {
        file(m).setLastModified(System.currentTimeMillis())
    }

    /**
     * Downloads one file, continuing a partial download if there is one, and
     * checks it against the hash the server gave.
     */
    fun download(base: String, token: String, m: MediaRef, cancelled: () -> Boolean, progress: (Long) -> Unit) {
        val part = File(dir, m.sha256 + ".part")
        var have = if (part.isFile) part.length() else 0L
        if (have > m.size) {
            part.delete()
            have = 0
        }
        if (have < m.size) {
            val c = URL(base + m.url).openConnection() as HttpURLConnection
            c.connectTimeout = 10000
            c.readTimeout = 30000
            c.setRequestProperty("Authorization", "Bearer $token")
            if (have > 0) c.setRequestProperty("Range", "bytes=$have-")
            try {
                val code = c.responseCode
                if (code == 200) have = 0 else if (code != 206) throw IOException("HTTP $code")
                RandomAccessFile(part, "rw").use { out ->
                    out.setLength(have)
                    out.seek(have)
                    c.inputStream.use { input ->
                        val buf = ByteArray(64 * 1024)
                        while (true) {
                            if (cancelled()) throw IOException("cancelled")
                            val n = input.read(buf)
                            if (n < 0) break
                            out.write(buf, 0, n)
                            have += n
                            progress(have)
                        }
                    }
                }
            } finally {
                c.disconnect()
            }
        }
        if (part.length() != m.size) throw IOException("incomplete download")
        if (sha256(part, cancelled) != m.sha256) {
            part.delete()
            throw IOException("checksum mismatch")
        }
        val dst = file(m)
        dst.delete()
        if (!part.renameTo(dst)) throw IOException("could not store the file")
    }

    private fun sha256(f: File, cancelled: () -> Boolean): String {
        val md = MessageDigest.getInstance("SHA-256")
        f.inputStream().use { input ->
            val buf = ByteArray(64 * 1024)
            while (true) {
                if (cancelled()) throw IOException("cancelled")
                val n = input.read(buf)
                if (n < 0) break
                md.update(buf, 0, n)
            }
        }
        return md.digest().joinToString("") { "%02x".format(it) }
    }

    /** Makes room for [need] bytes, deleting files outside [keep], oldest first. */
    fun makeRoom(need: Long, keep: Set<String>): Boolean {
        val wanted = need + MARGIN
        if (dir.usableSpace >= wanted) return true
        val used = inUse(keep)
        val others = dir.listFiles()?.filter { it.name.removeSuffix(".part") !in used }?.sortedBy { it.lastModified() }
        for (f in others ?: emptyList()) {
            f.delete()
            if (dir.usableSpace >= wanted) return true
        }
        return dir.usableSpace >= wanted
    }

    /** Drops files that no playlist has used for a week. */
    fun prune(keep: Set<String>) {
        val cutoff = System.currentTimeMillis() - 7L * 24 * 3600 * 1000
        val used = inUse(keep)
        dir.listFiles()?.forEach {
            if (it.name.removeSuffix(".part") !in used && it.lastModified() < cutoff) it.delete()
        }
    }

    fun clear() {
        dir.listFiles()?.forEach { it.delete() }
    }

    private companion object {
        const val MARGIN = 64L * 1024 * 1024 // storage left free for the rest of the system
    }
}
