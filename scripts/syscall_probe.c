// 运行时兼容门禁的 syscall 实际 errno 探针。
// 用法：syscall_probe <clone3|getrandom>；返回实际 errno（成功为 0）。
#define _GNU_SOURCE
#include <errno.h>
#include <stdio.h>
#include <string.h>
#include <sys/syscall.h>
#include <unistd.h>

#ifndef __NR_clone3
#define __NR_clone3 435
#endif

int main(int argc, char **argv) {
    const char *which = argc > 1 ? argv[1] : "clone3";
    errno = 0;
    long result;
    if (strcmp(which, "clone3") == 0) {
        result = syscall(__NR_clone3, (void *)0, (unsigned long)0);
    } else if (strcmp(which, "getrandom") == 0) {
        unsigned char buffer[16];
        result = syscall(__NR_getrandom, buffer, sizeof(buffer), 0U);
    } else {
        fprintf(stderr, "未知探针：%s\n", which);
        return 2;
    }
    if (result == -1) {
        printf("%s errno=%d (%s)\n", which, errno, strerror(errno));
        return errno;
    }
    printf("%s ok rc=%ld\n", which, result);
    return 0;
}
