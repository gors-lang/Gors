package cgen

const fileWriteRuntime = `
#include <errno.h>
#ifdef _WIN32
#include <windows.h>
#endif

static bool gors_replace_file(const char* from, const char* to) {
#ifdef _WIN32
    return MoveFileExA(from, to, MOVEFILE_REPLACE_EXISTING) != 0;
#else
    return rename(from, to) == 0;
#endif
}

[[maybe_unused]] static Result_bool_str gors_write_text(const char* path, const char* text, size_t size) {
    const char* error = "could not write file";
    size_t path_len = strlen(path);
    if (path_len == 0 || path_len > SIZE_MAX - 32)
        return (Result_bool_str){ .err = gors_str_new(error) };
    size_t directory = 0;
    for (size_t i = 0; i < path_len; ++i) {
        if (path[i] == '/') directory = i + 1;
#ifdef _WIN32
        if (path[i] == '\\') directory = i + 1;
#endif
    }
#ifdef _WIN32
    if (directory == 0 && path_len >= 2 && path[1] == ':') directory = 2;
#endif
    char* temp = gors_malloc(directory + 32);
    memcpy(temp, path, directory);
    FILE* file = NULL;
    for (int i = 0; i < 128; ++i) {
        snprintf(temp + directory, 32, ".gors-tmp-%d", i);
#ifdef _WIN32
        if (lstrcmpiA(temp, path) == 0) continue;
#else
        if (strcmp(temp, path) == 0) continue;
#endif
        file = fopen(temp, "wbx");
        if (file || errno != EEXIST) break;
    }
    bool ok = false;
    if (file) {
        if (size == SIZE_MAX) size = strlen(text);
        ok = fwrite(text, 1, size, file) == size;
        if (fclose(file) != 0) ok = false;
        if (ok) ok = gors_replace_file(temp, path);
        if (!ok) remove(temp);
    }
    gors_free(temp);
    if (!ok) return (Result_bool_str){ .err = gors_str_new(error) };
    return (Result_bool_str){ .ok = true, .val = true };
}
`

const removeFileRuntime = `
[[maybe_unused]] static Result_bool_str gors_remove_file(const char* path) {
    if (remove(path) != 0) {
        return (Result_bool_str){ .err = gors_str_new("could not remove file") };
    }
    return (Result_bool_str){ .ok = true, .val = true };
}
`

const stringSliceRuntime = `
[[maybe_unused]] static Slice_str gors_split(gors_str s, gors_str sep) {
    Slice_str out = {0};
    size_t sn = strlen(sep);
    if (sn == 0) {
        Slice_str_push(&out, gors_str_range(s, strlen(s)));
        return out;
    }
    const char* r = s;
    const char* hit;
    while ((hit = strstr(r, sep)) != 0) {
        Slice_str_push(&out, gors_str_range(r, (size_t)(hit - r)));
        r = hit + sn;
    }
    Slice_str_push(&out, gors_str_range(r, strlen(r)));
    return out;
}

[[maybe_unused]] static gors_str gors_join(Slice_str xs, gors_str sep) {
    size_t sep_len = strlen(sep), total = 0;
    for (int64_t i = 0; i < xs.len; i++) total += strlen(xs.data[i]);
    if (xs.len > 0) total += sep_len * (size_t)(xs.len - 1);
    char* out = (char*)gors_malloc(total + 1);
    char* w = out;
    for (int64_t i = 0; i < xs.len; i++) {
        size_t n = strlen(xs.data[i]);
        memcpy(w, xs.data[i], n);
        w += n;
        if (i + 1 < xs.len) {
            memcpy(w, sep, sep_len);
            w += sep_len;
        }
    }
    *w = '\0';
    return out;
}
`

const parseIntRuntime = `
[[maybe_unused]] static Result_int64_str gors_parse_int(gors_str s) {
    errno = 0;
    char* end = 0;
    long long v = strtoll(s, &end, 10);
    if (errno != 0 || end == s || *end != '\0') {
        return (Result_int64_str){ .err = gors_str_new("not an integer") };
    }
    return (Result_int64_str){ .ok = true, .val = (int64_t)v };
}
`

const readTextRuntime = `
[[maybe_unused]] static Result_str_str gors_read_text(gors_str path) {
    FILE* file = fopen(path, "rb");
    if (!file) {
        return (Result_str_str){ .err = gors_str_new("could not read file") };
    }
    size_t cap = 4096, len = 0;
    char* buf = (char*)gors_malloc(cap + 1);
    size_t n;
    while ((n = fread(buf + len, 1, cap - len, file)) != 0) {
        len += n;
        if (len == cap) {
            cap *= 2;
            buf = (char*)gors_realloc(buf, cap + 1);
        }
    }
    bool failed = ferror(file) != 0;
    fclose(file);
    if (failed) {
        gors_free(buf);
        return (Result_str_str){ .err = gors_str_new("could not read file") };
    }
    buf[len] = '\0';
    return (Result_str_str){ .ok = true, .val = buf };
}
`

const envRuntime = `
[[maybe_unused]] static Option_str gors_env_var(const char* name) {
    const char* value = getenv(name);
    if (!value) return (Option_str){0};
    return (Option_str){ .some = true, .val = gors_str_new(value) };
}
`
