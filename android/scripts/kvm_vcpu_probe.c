/* Return 0 if /dev/kvm can create a VM and a vCPU within 2 seconds.
   Nested KVM hosts sometimes report KVM as "usable" but crash or hang
   in KVM_CREATE_VCPU (this cloud box hits a kernel BUG in vmx_vcpu_create). */
#include <errno.h>
#include <fcntl.h>
#include <linux/kvm.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/ioctl.h>
#include <unistd.h>

static void on_alarm(int sig) { (void)sig; _exit(3); }

int main(void) {
  signal(SIGALRM, on_alarm);
  alarm(2);
  int k = open("/dev/kvm", O_RDWR);
  if (k < 0) return 1;
  int vm = ioctl(k, KVM_CREATE_VM, 0);
  if (vm < 0) return 2;
  int vcpu = ioctl(vm, KVM_CREATE_VCPU, (unsigned long)0);
  if (vcpu < 0) return 3;
  close(vcpu);
  close(vm);
  close(k);
  return 0;
}
