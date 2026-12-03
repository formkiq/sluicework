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
#include <sys/socket.h>
#include <sys/un.h>
#include <poll.h>
#include <time.h>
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
static volatile sig_atomic_t pending_signal, signal_sender;
static void fail(void) { fputs("Sluicework worker isolation refused startup\n", stderr); exit(125); }
static uid_t listener_uid;
static void forward(int sig, siginfo_t *info, void *context) {
    int saved = errno;
    (void)context;
    if (!pending_signal) {
        signal_sender = info && info->si_code == SI_KERNEL ? 3 : info && info->si_uid == listener_uid ? 1 : info && info->si_uid == 0 ? 2 : 0;
        pending_signal = sig;
    }
    if (child_pid > 0) kill(-(pid_t)child_pid, sig);
    errno = saved;
}
/* Best-effort fixed tokens only. The root supervisor owns this private socket;
 * the listener and workflow identities cannot submit or read records. */
static void record(const char *event, int code, int sig, int sender) {
    int saved = errno, fd = socket(AF_UNIX, SOCK_DGRAM | SOCK_NONBLOCK | SOCK_CLOEXEC, 0);
    if (fd >= 0) {
        struct sockaddr_un address = {.sun_family = AF_UNIX};
        strcpy(address.sun_path, "/run/sluicework-spot/lifecycle.sock");
        char message[128];
        int n = snprintf(message, sizeof(message), "launcher %s %d %d %d", event, code, sig, sender);
        struct iovec data = {.iov_base = message, .iov_len = n > 0 ? (size_t)n : 0};
        union { struct cmsghdr align; char bytes[CMSG_SPACE(sizeof(struct ucred))]; } control = {0};
        struct msghdr frame = {.msg_name = &address, .msg_namelen = sizeof(address), .msg_iov = &data, .msg_iovlen = 1, .msg_control = control.bytes, .msg_controllen = sizeof(control)};
        struct cmsghdr *header = CMSG_FIRSTHDR(&frame);
        header->cmsg_level = SOL_SOCKET; header->cmsg_type = SCM_CREDENTIALS; header->cmsg_len = CMSG_LEN(sizeof(struct ucred));
        /* The real UID stays signalable by the listener; authenticate the
         * effective root identity explicitly (the kernel checks this claim). */
        struct ucred identity = {.pid = getpid(), .uid = geteuid(), .gid = getegid()};
        memcpy(CMSG_DATA(header), &identity, sizeof(identity));
        if (n > 0 && (size_t)n < sizeof(message)) (void)sendmsg(fd, &frame, MSG_DONTWAIT | MSG_NOSIGNAL);
        close(fd);
    }
    errno = saved;
}
static double monotonic(void) {
    struct timespec value;
    if (clock_gettime(CLOCK_MONOTONIC, &value)) fail();
    return value.tv_sec + value.tv_nsec / 1e9;
}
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
    listener_uid = listener;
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
    if (sigprocmask(SIG_BLOCK, &blocked, &old)) fail();
    /* PDEATHSIG is tied to the spawning *thread*, not the listener process.
     * A pidfd watches the entire listener without PID reuse or thread churn.
     * Fail closed on kernels without pidfd support (reviewed images use 6.8+).
     */
    pid_t listener_pid = getppid();
    if (listener_pid <= 1) fail();
    int listener_fd = (int)syscall(SYS_pidfd_open, listener_pid, 0);
    struct pollfd parent_poll = {.fd = listener_fd, .events = POLLIN};
    if (listener_fd < 0 || getppid() != listener_pid || poll(&parent_poll, 1, 0) != 0) fail();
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
    if (setpgid(pid, pid) && errno != EACCES && errno != ESRCH) fail();
    struct sigaction action = {0}; action.sa_sigaction = forward; action.sa_flags = SA_SIGINFO; action.sa_mask = blocked;
    if (sigaction(SIGTERM, &action, NULL) || sigaction(SIGINT, &action, NULL) || sigaction(SIGHUP, &action, NULL)) fail();
    sigprocmask(SIG_SETMASK, &old, NULL);
    record("started", -1, 0, 0);
    int status, parent_gone = 0, reported_signal = 0;
    double stop_deadline = 0;
    for (;;) {
        siginfo_t outcome = {0};
        int result = waitid(P_PID, (id_t)pid, &outcome, WEXITED | WNOHANG | WNOWAIT);
        if (result == 0 && outcome.si_pid == pid) {
            /* Retain the zombie's PID until group cleanup, avoiding PID reuse
             * between reap and a privileged signal to that process group. */
            if (sigprocmask(SIG_BLOCK, &blocked, NULL)) fail();
            child_pid = 0;
            (void)kill(-pid, SIGKILL);
            while (waitpid(pid, &status, 0) < 0) if (errno != EINTR) fail();
            break;
        }
        if (result < 0 && errno != EINTR) fail();
        if (pending_signal && !reported_signal) {
            reported_signal = 1;
            record("signal", -1, pending_signal, signal_sender);
            stop_deadline = monotonic() + 10;
        }
        int ready = poll(&parent_poll, 1, 100);
        if (ready < 0 && errno != EINTR) fail();
        if (ready > 0 && !parent_gone) {
            parent_gone = 1;
            record("parent_exit", -1, SIGTERM, 1);
            (void)kill(-pid, SIGTERM);
            stop_deadline = monotonic() + 10;
            /* Stop polling a permanently readable pidfd. */
            parent_poll.fd = -1;
        }
        if (stop_deadline && monotonic() >= stop_deadline) (void)kill(-pid, SIGKILL);
    }
    if (pending_signal && !reported_signal) record("signal", -1, pending_signal, signal_sender);
    close(listener_fd);
    child_pid = 0;
    record("exited", WIFEXITED(status) ? WEXITSTATUS(status) : -1, WIFSIGNALED(status) ? WTERMSIG(status) : 0, 0);
    if (WIFEXITED(status)) return WEXITSTATUS(status);
    return WIFSIGNALED(status) ? 128 + WTERMSIG(status) : 125;
}
