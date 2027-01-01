package io.github.untitled572.pixc.android

import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import java.net.InetAddress

internal enum class PictureDirection(val parameter: String, val label: String) {
    Landscape("landscape", "横图"),
    Portrait("portrait", "竖图"),
    Square("square", "方图");

    companion object {
        fun fromDimensions(width: Int, height: Int): PictureDirection = when {
            width.toLong() * 10 > height.toLong() * 11 -> Landscape
            height.toLong() * 10 > width.toLong() * 11 -> Portrait
            else -> Square
        }
    }
}

internal enum class OrientationFilter(val key: String, val label: String) {
    Adaptive("adaptive", "自适应"),
    Any("any", "不限"),
    Landscape("landscape", "横图"),
    Portrait("portrait", "竖图"),
    Square("square", "方图");

    fun resolve(screen: PictureDirection): String = when (this) {
        Adaptive -> screen.parameter
        Any -> "any"
        Landscape -> "landscape"
        Portrait -> "portrait"
        Square -> "square"
    }

    companion object {
        fun fromKey(key: String?): OrientationFilter =
            entries.firstOrNull { it.key == key } ?: Adaptive
    }
}

internal class PixCConnection private constructor(
    val enteredUrl: HttpUrl,
    private val baseUrl: HttpUrl,
    private val randomUrl: HttpUrl
) {
    fun nextRandom(orientation: String): HttpUrl = randomUrl.newBuilder()
        .setQueryParameter("format", "json")
        .setQueryParameter("orientation", orientation)
        .removeAllQueryParameters("delivery")
        .build()

    fun pageImageUrl(illustId: Long, pageIndex: Int, size: String = "large", selectionId: String? = null): HttpUrl =
        baseUrl.newBuilder()
            .addPathSegment("i")
            .addPathSegment(illustId.toString())
            .addPathSegment(pageIndex.toString())
            .addQueryParameter("format", "image")
            .addQueryParameter("size", size)
            .apply {
                if (!selectionId.isNullOrBlank()) addQueryParameter("selection_id", selectionId)
            }
            .build()

    fun adminApi(vararg segments: String): HttpUrl = baseUrl.newBuilder()
        .addPathSegments("admin/api")
        .apply { segments.forEach { addPathSegment(it) } }
        .build()

    fun matchesOrigin(url: HttpUrl): Boolean =
        url.scheme == enteredUrl.scheme && url.host == enteredUrl.host && url.port == enteredUrl.port

    companion object {
        fun parse(text: String): PixCConnection {
            val url = text.trim().toHttpUrlOrNull()
                ?: throw PixCException("请输入完整的 HTTP 或 HTTPS 地址")
            if (url.username.isNotEmpty() || url.password.isNotEmpty() || url.fragment != null) {
                throw PixCException("链接中不能包含账号、密码或片段")
            }
            val path = url.encodedPath.trimEnd('/')
            val base = when {
                path.endsWith("/random") -> path.removeSuffix("/random")
                path.endsWith("/admin") -> path.removeSuffix("/admin")
                else -> path
            }
            val randomPath = if (base.isEmpty()) "/random" else "$base/random"
            return PixCConnection(
                enteredUrl = url,
                baseUrl = url.newBuilder().encodedPath("$base/").query(null).build(),
                randomUrl = url.newBuilder().encodedPath(randomPath).build()
            )
        }
    }
}

internal fun isPrivateAddress(address: InetAddress): Boolean {
    val bytes = address.address
    val carrierGrade = bytes.size == 4 && bytes[0].toInt() == 100 &&
        ((bytes[1].toInt() and 0xc0) == 0x40)
    val uniqueLocal = bytes.size == 16 && ((bytes[0].toInt() and 0xfe) == 0xfc)
    return address.isLoopbackAddress || address.isSiteLocalAddress || address.isLinkLocalAddress ||
        carrierGrade || uniqueLocal
}

internal class PixCException(message: String) : Exception(message)
