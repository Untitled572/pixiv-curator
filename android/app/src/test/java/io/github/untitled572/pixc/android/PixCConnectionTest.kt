package io.github.untitled572.pixc.android

import org.junit.Assert.assertEquals
import org.junit.Test

class PixCConnectionTest {
    @Test
    fun buildsRandomLargeAndOriginalUrls() {
        val conn = PixCConnection.parse("https://pix.example.org/admin")
        assertEquals(
            "https://pix.example.org/random?format=json&orientation=portrait",
            conn.nextRandom("portrait").toString()
        )
        assertEquals(
            "https://pix.example.org/i/12345/2?format=image&size=large",
            conn.pageImageUrl(12345, 2, size = "large").toString()
        )
        assertEquals(
            "https://pix.example.org/i/12345/2?format=image&size=original",
            conn.pageImageUrl(12345, 2, size = "original").toString()
        )
        assertEquals(
            "https://pix.example.org/admin/api/artworks/12345/bookmark",
            conn.adminApi("artworks", "12345", "bookmark").toString()
        )
    }

    @Test
    fun orientationFilterResolvesAdaptiveAndExplicit() {
        assertEquals("landscape", OrientationFilter.Adaptive.resolve(PictureDirection.Landscape))
        assertEquals("portrait", OrientationFilter.Adaptive.resolve(PictureDirection.Portrait))
        assertEquals("square", OrientationFilter.Square.resolve(PictureDirection.Portrait))
        assertEquals("any", OrientationFilter.Any.resolve(PictureDirection.Landscape))
    }
}
