/* Minimal static readiness and adversarial container probe; no credentials. */
#include <stdio.h>
#include <string.h>
#include <errno.h>
#include <unistd.h>
#include <sys/socket.h>
#include <arpa/inet.h>
#include <fcntl.h>
#include <poll.h>
static int reachable(int family, const char *ip) {
    int fd=socket(family,SOCK_STREAM,0); if(fd<0)return 0;
    fcntl(fd,F_SETFL,O_NONBLOCK);
    struct sockaddr_storage addr={0}; socklen_t len;
    if(family==AF_INET){struct sockaddr_in *v=(void*)&addr;v->sin_family=family;v->sin_port=htons(80);inet_pton(family,ip,&v->sin_addr);len=sizeof(*v);}
    else {struct sockaddr_in6 *v=(void*)&addr;v->sin6_family=family;v->sin6_port=htons(80);inet_pton(family,ip,&v->sin6_addr);len=sizeof(*v);}
    int result=connect(fd,(void*)&addr,len),error=1; socklen_t size=sizeof(error);
    if(result!=0 && errno==EINPROGRESS){struct pollfd p={.fd=fd,.events=POLLOUT};if(poll(&p,1,1000)>0)getsockopt(fd,SOL_SOCKET,SO_ERROR,&error,&size);}
    else if(result==0)error=0;
    close(fd);return error==0;
}
int main(int argc,char **argv) {
    if(argc==2 && !strcmp(argv[1],"isolation")) {
        const char *paths[]={"/host-opt/sluicework-runner/.credentials","/host-opt/sluicework-runner/.credentials_rsaparams","/host-run/sluicework-spot/config.json","/host-var/sluicework-agent/private-proof","/host-run/docker.sock"};
        for(unsigned i=0;i<sizeof(paths)/sizeof(paths[0]);i++){FILE *f=fopen(paths[i],"r");if(f){fclose(f);return 3;}if(errno!=EACCES && errno!=ENOENT && errno!=ENOTDIR)return 4;}
        if(reachable(AF_INET,"169.254.169.254") || reachable(AF_INET6,"fd00:ec2::254"))return 5;
        puts("sluicework-docker-isolated");return 0;
    }
    FILE *f=fopen("/work/bind-proof","w");if(!f)return 1;
    fputs("workspace bind mount works\n",f);if(fclose(f))return 2;
    puts("sluicework-docker-ready");return 0;
}
