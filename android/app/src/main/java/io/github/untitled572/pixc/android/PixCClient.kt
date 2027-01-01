package io.github.untitled572.pixc.android

import android.graphics.Bitmap
import android.graphics.ImageDecoder
import android.os.SystemClock
import android.security.NetworkSecurityPolicy
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import okhttp3.Call
import okhttp3.Dns
import okhttp3.HttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import okhttp3.ResponseBody
import org.json.JSONArray
import org.json.JSONObject
import java.io.EOFException
import java.io.File
import java.io.IOException
import java.net.InetAddress
import java.net.Proxy
import java.net.SocketException
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.coroutines.coroutineContext
import kotlin.math.roundToInt
import javax.net.ssl.SSLException

internal data class PageImage(
    val pageIndex: Int,
    val cacheFile: File,
    val bitmap: Bitmap,
    val mimeType: String,
    val width: Int,
    val height: Int,
    val bytes: Long,
    val elapsedMillis: Long
)

internal data class ArtworkPayload(
    val illustId: Long,
    val artistId: Long,
    val artistName: String?,
    val title: String?,
    val pageIndex: Int,
    val pageCount: Int,
    val pageIndices: List<Int>,
    val selectionId: String?,
    val originalWidth: Int,
    val originalHeight: Int,
    val responseCode: Int,
    val requestPath: String,
    val initialPage: PageImage
)

internal enum class Vote(val parameter: String) {
    Like("like"),
    Dislike("dislike");

    companion object {
        fun fromWire(value: String?): Vote? = entries.firstOrNull { it.parameter == value }
    }
}

internal class PixCClient {
    private val https = OkHttpClient.Builder()
        .callTimeout(60, TimeUnit.SECONDS)
        .connectTimeout(10, TimeUnit.SECONDS)
        .readTimeout(45, TimeUnit.SECONDS)
        .followRedirects(false)
        .retryOnConnectionFailure(false)
        .build()

    private val lan = https.newBuilder()
        .proxy(Proxy.NO_PROXY)
        .dns(object : Dns {
            override fun lookup(hostname: String): List<InetAddress> {
                val addresses = Dns.SYSTEM.lookup(hostname)
                if (addresses.any { !isPrivateAddress(it) }) {
                    throw UnknownHostException("HTTP server is outside the local network")
                }
                return addresses
            }
        })
        .build()

    suspend fun getRandomArtwork(
        connection: PixCConnection,
        orientation: String,
        file: File
    ): ArtworkPayload = withContext(Dispatchers.IO) {
        ensureParentDir(file)
        val url = connection.nextRandom(orientation)
        val started = SystemClock.elapsedRealtime()
        val retry = RequestRetry()
        val meta = retry.run {
            requestStage("作品信息") { fetchRandomMeta(connection, url) }
        }
        val imageUrl = connection.pageImageUrl(
            illustId = meta.illustId,
            pageIndex = meta.pageIndex,
            size = "large",
            selectionId = meta.selectionId
        )
        val mime = retry.run {
            requestStage("大图加载") { fetchImageFile(connection, imageUrl, file) }
        }
        coroutineContext.ensureActive()
        val pageImage = decodePageImage(meta.pageIndex, file, mime, SystemClock.elapsedRealtime() - started)
        ArtworkPayload(
            illustId = meta.illustId,
            artistId = meta.artistId,
            artistName = meta.artistName,
            title = meta.title,
            pageIndex = meta.pageIndex,
            pageCount = meta.pageCount,
            pageIndices = meta.pageIndices,
            selectionId = meta.selectionId,
            originalWidth = meta.width,
            originalHeight = meta.height,
            responseCode = meta.code,
            requestPath = "${url.encodedPath}?orientation=$orientation",
            initialPage = pageImage
        )
    }

    suspend fun getArtworkPage(
        connection: PixCConnection,
        illustId: Long,
        pageIndex: Int,
        file: File
    ): PageImage = withContext(Dispatchers.IO) {
        ensureParentDir(file)
        val started = SystemClock.elapsedRealtime()
        val imageUrl = connection.pageImageUrl(illustId, pageIndex, size = "large")
        val retry = RequestRetry()
        val mime = retry.run {
            requestStage("分页加载") { fetchImageFile(connection, imageUrl, file) }
        }
        coroutineContext.ensureActive()
        decodePageImage(pageIndex, file, mime, SystemClock.elapsedRealtime() - started)
    }

    suspend fun downloadOriginal(
        connection: PixCConnection,
        illustId: Long,
        pageIndex: Int,
        file: File
    ): String = withContext(Dispatchers.IO) {
        ensureParentDir(file)
        val imageUrl = connection.pageImageUrl(illustId, pageIndex, size = "original")
        val retry = RequestRetry()
        retry.run {
            requestStage("原图下载") { fetchImageFile(connection, imageUrl, file) }
        }
    }

    suspend fun checkToken(connection: PixCConnection, token: String) = withContext(Dispatchers.IO) {
        val url = connection.adminApi("settings", "preferences")
        val request = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .build()
        client(connection, url).newCall(request).withResponse { response ->
            if (!response.isSuccessful) throw adminError(response.code)
        }
    }

    suspend fun submitFeedback(
        connection: PixCConnection,
        token: String,
        illustId: Long,
        pageIndex: Int,
        vote: Vote?
    ): Vote? = withContext(Dispatchers.IO) {
        val url = connection.adminApi("image-feedback")
        val body = JSONObject()
            .put("illust_id", illustId.toString())
            .put("page_index", pageIndex)
            .put("value", vote?.parameter ?: "neutral")
            .toString()
            .toRequestBody("application/json".toMediaType())
        val request = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .put(body)
            .build()
        client(connection, url).newCall(request).withResponse { response ->
            if (!response.isSuccessful) throw adminError(response.code)
            val payload = runCatching {
                response.body?.source()?.readUtf8AtMost(4096)?.let(::JSONObject)
            }.getOrNull()
            when (val value = payload?.optString("value")) {
                "neutral" -> null
                "like", "dislike" -> Vote.fromWire(value)
                else -> throw PixCException("服务器未确认反馈状态，请重试")
            }
        }
    }

    suspend fun bookmarkArtwork(
        connection: PixCConnection,
        token: String,
        illustId: Long
    ): Int = withContext(Dispatchers.IO) {
        val url = connection.adminApi("artworks", illustId.toString(), "bookmark")
        val request = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $token")
            .header("Accept", "application/json")
            .post("{}".toRequestBody("application/json".toMediaType()))
            .build()
        client(connection, url).newCall(request).withResponse { response ->
            if (response.code == 409) {
                throw PixCException("服务端尚未配置可用的 Pixiv 账号")
            }
            if (!response.isSuccessful) throw adminError(response.code)
            val payload = runCatching {
                response.body?.source()?.readUtf8AtMost(4096)?.let(::JSONObject)
            }.getOrNull()
            payload?.optInt("queued", 0) ?: 0
        }
    }

    private data class RandomMeta(
        val code: Int,
        val illustId: Long,
        val artistId: Long,
        val artistName: String?,
        val title: String?,
        val pageIndex: Int,
        val pageCount: Int,
        val pageIndices: List<Int>,
        val width: Int,
        val height: Int,
        val selectionId: String?
    )

    private suspend fun fetchRandomMeta(connection: PixCConnection, url: HttpUrl): RandomMeta {
        val request = Request.Builder()
            .url(url)
            .header("Accept", "application/json")
            .build()
        return client(connection, url).newCall(request).withResponse { response ->
            if (!response.isSuccessful) throw httpFailure(response, metadata = true)
            val body = response.body ?: throw PixCException("服务器没有返回作品信息")
            if (body.contentType()?.subtype?.contains("json") != true) {
                throw PixCException("地址没有返回 Pixiv Curator 的 JSON 响应")
            }
            try {
                val json = JSONObject(body.source().readUtf8AtMost(64 * 1024L))
                val illustId = json.optString("illust_id").toLongOrNull()
                    ?: json.optLong("illust_id").takeIf { it > 0 }
                    ?: throw PixCException("响应缺少作品 ID")
                val artistId = json.optString("artist_id").toLongOrNull()
                    ?: json.optLong("artist_id", 0L)
                val pageIndex = json.optInt("page_index", 0).coerceAtLeast(0)
                val rawIndices = json.optJSONArray("page_indices").intList()
                val indices = if (rawIndices.isNotEmpty()) {
                    if (pageIndex in rawIndices) rawIndices else (rawIndices + pageIndex).sorted()
                } else {
                    listOf(pageIndex)
                }
                val pageCount = json.optInt("page_count", indices.size).coerceAtLeast(indices.size)
                RandomMeta(
                    code = response.code,
                    illustId = illustId,
                    artistId = artistId,
                    artistName = json.optString("artist_name", "").trim().takeIf { it.isNotEmpty() },
                    title = json.optString("title", "").trim().takeIf { it.isNotEmpty() },
                    pageIndex = pageIndex,
                    pageCount = pageCount,
                    pageIndices = indices,
                    width = json.optInt("width", 0),
                    height = json.optInt("height", 0),
                    selectionId = json.optString("selection_id", "").trim().takeIf { it.isNotEmpty() }
                )
            } catch (_: org.json.JSONException) {
                throw PixCException("服务器返回的作品信息无效")
            }
        }
    }

    private suspend fun fetchImageFile(connection: PixCConnection, firstUrl: HttpUrl, file: File): String {
        var url = firstUrl
        repeat(6) {
            coroutineContext.ensureActive()
            val request = Request.Builder().url(url).header("Accept", "image/*").build()
            val next = client(connection, url).newCall(request).withResponse { response ->
                if (response.code in setOf(301, 302, 303, 307, 308)) {
                    val loc = response.header("Location")?.let { url.resolve(it) }
                        ?: throw PixCException("图片重定向地址无效")
                    Pair<HttpUrl?, String>(loc, "")
                } else {
                    if (!response.isSuccessful) throw httpFailure(response, metadata = false)
                    val body = response.body ?: throw PixCException("服务器没有返回图片")
                    val mime = body.contentType()?.let { "${it.type}/${it.subtype}" } ?: "image/jpeg"
                    copyStream(body, file)
                    Pair<HttpUrl?, String>(null, mime)
                }
            }
            if (next.first == null) return next.second
            url = next.first!!
        }
        throw PixCException("图片重定向次数过多")
    }

    private fun decodePageImage(pageIndex: Int, file: File, fallbackMime: String, elapsedMillis: Long): PageImage {
        var mime = fallbackMime
        var width = 0
        var height = 0
        val bitmap = try {
            ImageDecoder.decodeBitmap(ImageDecoder.createSource(file)) { decoder, info, _ ->
                if (info.mimeType.isNotBlank()) mime = info.mimeType
                width = info.size.width
                height = info.size.height
                val scale = minOf(1.0, 2560.0 / maxOf(width, height))
                decoder.setTargetSize(
                    (width * scale).roundToInt().coerceAtLeast(1),
                    (height * scale).roundToInt().coerceAtLeast(1)
                )
                decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
            }
        } catch (_: IOException) {
            throw RequestFailure("图片解码失败，请刷新重试")
        }
        return PageImage(
            pageIndex = pageIndex,
            cacheFile = file,
            bitmap = bitmap,
            mimeType = mime,
            width = width,
            height = height,
            bytes = file.length(),
            elapsedMillis = elapsedMillis
        )
    }

    fun validateAddress(connection: PixCConnection) {
        client(connection, connection.enteredUrl)
    }

    private fun client(connection: PixCConnection, url: HttpUrl): OkHttpClient {
        if (url.isHttps) return https
        if (!connection.matchesOrigin(url)) {
            throw PixCException("HTTP 图片链接必须来自所配置的局域网服务")
        }
        if (!NetworkSecurityPolicy.getInstance().isCleartextTrafficPermitted(url.host)) {
            throw PixCException("此地址请使用 HTTPS，或用受支持的局域网 .local 域名")
        }
        return lan
    }

    private fun ensureParentDir(file: File) {
        val dir = file.parentFile ?: throw PixCException("无法创建图片缓存")
        if (!dir.isDirectory && !dir.mkdirs() && !dir.isDirectory) {
            throw PixCException("无法创建图片缓存")
        }
    }

    private suspend fun copyStream(body: ResponseBody, file: File) {
        val maxBytes = 64L * 1024 * 1024
        if (body.contentLength() > maxBytes) throw PixCException("图片超过 64 MB")
        body.byteStream().use { input ->
            file.outputStream().buffered().use { output ->
                val buffer = ByteArray(32 * 1024)
                var total = 0L
                while (true) {
                    coroutineContext.ensureActive()
                    val count = input.read(buffer)
                    if (count < 0) break
                    total += count
                    if (total > maxBytes) throw PixCException("图片超过 64 MB")
                    output.write(buffer, 0, count)
                }
            }
        }
    }

    private fun httpFailure(response: Response, metadata: Boolean): RequestFailure {
        val code = response.code
        val stage = if (metadata) "获取作品失败" else "下载图片失败"
        val message = when (code) {
            404 -> if (metadata) "当前方向或规则下暂无可抽取作品" else "该作品或分页已不可用（HTTP 404）"
            429 -> "$stage，请求过于频繁，请稍后重试"
            502, 503, 504 -> "$stage（HTTP $code），请检查服务端与代理"
            else -> "$stage（HTTP $code）"
        }
        val retryDelay = if (code in setOf(408, 500, 502, 503, 504)) 400L else null
        return RequestFailure(message, retryDelay)
    }

    private fun adminError(code: Int): PixCException = when (code) {
        401, 403 -> PixCException("管理 Token 无效或权限不足")
        404 -> PixCException("当前作品不存在或服务端版本不支持此接口")
        429 -> PixCException("操作太频繁，请稍后重试")
        else -> PixCException("操作失败（HTTP $code）")
    }
}

private class RequestFailure(message: String, val retryDelay: Long? = null) : Exception(message)

private class RequestRetry {
    private var used = false

    suspend fun <T> run(fetch: suspend () -> T): T {
        try {
            return fetch()
        } catch (error: RequestFailure) {
            val wait = error.retryDelay ?: throw error
            if (used || wait > 3_000L) throw error
            used = true
            delay(wait)
            return fetch()
        }
    }
}

private suspend fun <T> requestStage(stage: String, fetch: suspend () -> T): T {
    try {
        return fetch()
    } catch (error: PixCException) {
        throw RequestFailure("${stage}失败：${error.message}")
    } catch (error: IOException) {
        coroutineContext.ensureActive()
        val reason = error.userMessage("连接中断或读取失败")
        val retry = error is SocketTimeoutException || error is SocketException || error is EOFException || error.cause is EOFException
        throw RequestFailure("${stage}失败：$reason", if (retry) 350L else null)
    }
}

private suspend fun <T> Call.withResponse(consume: suspend (Response) -> T): T = coroutineScope {
    val finished = AtomicBoolean(false)
    val cancelCall = launch(start = CoroutineStart.UNDISPATCHED) {
        try {
            awaitCancellation()
        } finally {
            if (!finished.get()) this@withResponse.cancel()
        }
    }
    try {
        execute().use { consume(it) }
    } finally {
        finished.set(true)
        cancelCall.cancel()
    }
}

private fun JSONArray?.intList(): List<Int> = if (this == null) emptyList() else
    (0 until length()).mapNotNull { i -> optInt(i, -1).takeIf { it >= 0 } }.distinct().sorted()

private fun okio.BufferedSource.readUtf8AtMost(limit: Long): String {
    if (request(limit + 1)) throw PixCException("服务器响应过大")
    return readUtf8()
}

internal fun Throwable.userMessage(fallback: String): String = when (this) {
    is PixCException, is RequestFailure -> message ?: fallback
    is SocketTimeoutException -> "连接超时，请稍后重试"
    is UnknownHostException -> "找不到服务器，请检查地址和网络"
    is SSLException -> "HTTPS 证书验证失败，请检查服务器证书"
    else -> fallback
}
