#include "ReadBarcode.h"
#include "BarcodeFormat.h"
#include "ReaderOptions.h"

#include <algorithm>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <exception>
#include <string>
#include <string_view>

#ifdef __EMSCRIPTEN__
#include <emscripten.h>
#define ZX_EXPORT extern "C" EMSCRIPTEN_KEEPALIVE
#else
#define ZX_EXPORT extern "C"
#endif

namespace {

void appendJSONString(std::string& out, std::string_view s) {
    out.push_back('"');
    for (unsigned char c : s) {
        switch (c) {
            case '"':  out.append("\\\""); break;
            case '\\': out.append("\\\\"); break;
            case '\b': out.append("\\b"); break;
            case '\f': out.append("\\f"); break;
            case '\n': out.append("\\n"); break;
            case '\r': out.append("\\r"); break;
            case '\t': out.append("\\t"); break;
            default:
                if (c < 0x20) {
                    char buf[7];
                    std::snprintf(buf, sizeof(buf), "\\u%04x", static_cast<unsigned int>(c));
                    out.append(buf);
                } else {
                    out.push_back(static_cast<char>(c));
                }
                break;
        }
    }
    out.push_back('"');
}

char* allocStringResult(const std::string& s, int* out_len) {
    if (out_len) {
        *out_len = static_cast<int>(s.size());
    }
    char* buf = static_cast<char*>(std::malloc(s.size() + 1));
    if (!buf) {
        if (out_len) {
            *out_len = 0;
        }
        return nullptr;
    }
    std::memcpy(buf, s.data(), s.size());
    buf[s.size()] = '\0';
    return buf;
}

char* makeErrorJSON(std::string_view msg, int* out_len) {
    std::string out = "{\"ok\":false,\"error\":";
    appendJSONString(out, msg);
    out.push_back('}');
    return allocStringResult(out, out_len);
}

} // namespace

ZX_EXPORT void* zxing_malloc(size_t size) {
    return std::malloc(size);
}

ZX_EXPORT void zxing_free(void* ptr) {
    std::free(ptr);
}

ZX_EXPORT char* zxing_read_barcodes_lum(
    const uint8_t* lum_data,
    int width,
    int height,
    const char* formats_str,
    int try_harder,
    int try_rotate,
    int try_invert,
    int try_downscale,
    int downscale_threshold,
    int downscale_factor,
    int min_line_count,
    int max_symbols,
    int* out_len
) {
    if (!lum_data || width <= 0 || height <= 0) {
        return makeErrorJSON("invalid image data or dimensions", out_len);
    }

    try {
        ZXing::ImageView view(lum_data, width, height, ZXing::ImageFormat::Lum);
        ZXing::ReaderOptions opts;
        opts.setTryHarder(try_harder != 0);
        opts.setTryRotate(try_rotate != 0);
        opts.setTryInvert(try_invert != 0);
        opts.setTryDownscale(try_downscale != 0);
        opts.setTextMode(ZXing::TextMode::Plain);

        if (downscale_threshold > 0) {
            opts.setDownscaleThreshold(static_cast<uint16_t>(std::min(downscale_threshold, 65535)));
        }
        if (downscale_factor >= 2 && downscale_factor <= 8) {
            opts.setDownscaleFactor(static_cast<uint8_t>(downscale_factor));
        }
        if (min_line_count > 0) {
            opts.setMinLineCount(static_cast<uint8_t>(std::min(min_line_count, 255)));
        }
        if (max_symbols > 0) {
            opts.setMaxNumberOfSymbols(static_cast<uint8_t>(std::min(max_symbols, 255)));
        }
        if (formats_str && formats_str[0] != '\0') {
            opts.setFormats(ZXing::BarcodeFormatsFromString(formats_str));
        }

        auto barcodes = ZXing::ReadBarcodes(view, opts);

        std::string out = "{\"ok\":true,\"results\":[";
        bool first = true;
        for (const auto& b : barcodes) {
            if (!b.isValid()) {
                continue;
            }
            if (!first) {
                out.push_back(',');
            }
            first = false;
            out.append("{\"format\":");
            appendJSONString(out, ZXing::ToString(b.format()));
            out.append(",\"text\":");
            appendJSONString(out, b.text());
            const auto& pos = b.position();
            char ptBuf[128];
            std::snprintf(
                ptBuf,
                sizeof(ptBuf),
                ",\"points\":[[%d,%d],[%d,%d],[%d,%d],[%d,%d]]}",
                pos.topLeft().x, pos.topLeft().y,
                pos.topRight().x, pos.topRight().y,
                pos.bottomRight().x, pos.bottomRight().y,
                pos.bottomLeft().x, pos.bottomLeft().y
            );
            out.append(ptBuf);
        }
        out.append("]}");
        return allocStringResult(out, out_len);
    } catch (const std::exception& e) {
        return makeErrorJSON(e.what(), out_len);
    } catch (...) {
        return makeErrorJSON("unknown C++ exception", out_len);
    }
}

#ifdef __EMSCRIPTEN__
int main() {
    return 0;
}
#endif
