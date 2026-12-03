/* Versioned Linux-only privilege boundary for the anonymous-pipe worker protocol.
 * Only the listener group can execute this setuid helper. No caller paths,
 * commands, environment or identities are accepted. Job code never runs as root.
 */
#define _GNU_SOURCE
#include <sys/types.h>
#include <sys/stat.h>
#include <sys/prctl.h>
#include <sys/wait.h>
#include <sys/syscall.h>
#include <linux/capability.h>
#include <dirent.h>
#include <errno.h>
#include <fcntl.h>
#include <grp.h>
#include <pwd.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

static volatile sig_atomic_t child_pid;
static void fail(void) { fputs("Sluicework worker isolation refused startup\n", stderr); exit(125); }
static void forward(int sig) { if (child_pid > 0) kill(-(pid_t)child_pid, sig); }
static int pipe_fd(const char *arg, uid_t owner, int direction) {
    char *end; errno = 0;
    long n = strtol(arg, &end, 10);
    if (errno || !*arg || *end || n < 3 || n > 1048575) fail();
    struct stat st;
    int flags = fcntl((int)n, F_GETFL);
    if (flags < 0 || (flags & O_ACCMODE) != direction || fstat((int)n, &st) || !S_ISFIFO(st.st_mode) || st.st_uid != owner) fail();
    return (int)n;
}
int main(int argc, char **argv) {
    if (clearenv() || geteuid() != 0 || argc != 4 || strcmp(argv[1], "spawnclient")) fail();
    struct passwd *pw = getpwnam("sluicework-agent");
    if (!pw || !pw->pw_uid || getuid() != pw->pw_uid) fail();
    uid_t listener = pw->pw_uid;
    pw = getpwnam("runner");
    if (!pw || !pw->pw_uid || pw->pw_uid == listener) fail();
    uid_t job = pw->pw_uid; gid_t group = pw->pw_gid;
    int input = pipe_fd(argv[2], listener, O_RDONLY), output = pipe_fd(argv[3], listener, O_WRONLY);
    if (input == output) fail();
    /* Parent remains signalable by its listener real UID and forwards shutdown.
     * The child has a distinct UID; cancellation otherwise cannot signal it.
     */
    sigset_t blocked, old;
    sigemptyset(&blocked); sigaddset(&blocked, SIGTERM); sigaddset(&blocked, SIGINT); sigaddset(&blocked, SIGHUP);
    if (sigprocmask(SIG_BLOCK, &blocked, &old) || prctl(PR_SET_PDEATHSIG, SIGTERM)) fail();
    pid_t parent = getpid();
    pid_t pid = fork();
    if (pid < 0) fail();
    if (pid == 0) {
        if (setpgid(0, 0) || prctl(PR_SET_KEEPCAPS, 0) || setgroups(1, &group) || setresgid(group, group, group) || setresuid(job, job, job) || prctl(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)) fail();
        struct __user_cap_header_struct header = {_LINUX_CAPABILITY_VERSION_3, 0};
        struct __user_cap_data_struct caps[2] = {{0}};
        if (syscall(SYS_capset, &header, caps)) fail();
        if (prctl(PR_SET_PDEATHSIG, SIGKILL) || getppid() != parent) fail();
        umask(0077);
        if (chdir("/opt/sluicework-worker/bin")) fail();
        DIR *fds = opendir("/proc/self/fd");
        if (!fds) fail();
        struct dirent *entry;
        while ((entry = readdir(fds))) {
            char *end; long fd = strtol(entry->d_name, &end, 10);
            if (!*end && fd > 2 && fd != input && fd != output && fd != dirfd(fds)) close((int)fd);
        }
        closedir(fds);
        if (setenv("SLUICEWORK_RUNNER_PROFILE", "x64-docker", 1) || setenv("HOME", "/home/runner", 1) || setenv("PATH", "/usr/local/bin:/usr/bin:/bin", 1) ||
            setenv("TMPDIR", "/home/runner/tmp", 1) || setenv("DOCKER_HOST", "unix:///run/sluicework-docker/docker.sock", 1) ||
            setenv("ACTIONS_RUNNER_HOOK_JOB_STARTED", "/usr/local/libexec/sluicework-spot-start.sh", 1) ||
            setenv("ACTIONS_RUNNER_CONTAINER_HOOKS", "/usr/local/libexec/sluicework-docker/deny-containers.js", 1) ||
            setenv("CARGO_BUILD_JOBS", "2", 1) || setenv("CMAKE_BUILD_PARALLEL_LEVEL", "2", 1) ||
            setenv("MAKEFLAGS", "-j2", 1) || setenv("NX_PARALLEL", "2", 1) || setenv("OMP_NUM_THREADS", "2", 1) || setenv("OPENBLAS_NUM_THREADS", "2", 1)) fail();
        sigprocmask(SIG_SETMASK, &old, NULL);
        execv("/opt/sluicework-worker/bin/Runner.Worker", argv);
        fail();
    }
    child_pid = pid;
    struct sigaction action = {0}; action.sa_handler = forward; sigemptyset(&action.sa_mask);
    if (sigaction(SIGTERM, &action, NULL) || sigaction(SIGINT, &action, NULL) || sigaction(SIGHUP, &action, NULL)) fail();
    sigprocmask(SIG_SETMASK, &old, NULL);
    int status;
    while (waitpid(pid, &status, 0) < 0) if (errno != EINTR) fail();
    child_pid = 0;
    if (WIFEXITED(status)) return WEXITSTATUS(status);
    return WIFSIGNALED(status) ? 128 + WTERMSIG(status) : 125;
}
