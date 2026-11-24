#!/bin/bash
# SPDX-License-Identifier: GPL-3.0-only
#
# Cluster recovery after a reboot. First, the script removes the shutdown
# corpses in all namespaces. These are pods that the reboot left stuck with
# the terminated reason ContainerStatusUnknown. They block the DaemonSet
# status, for example ovs-ovn shows Ready=0 while its real pod is healthy.
# Then the script waits until the kube-ovn core workloads are ready.
#
# A host service that needs a ready cluster must declare Wants= and After= on
# this unit directly (the same boot transaction, no target between). The
# script is idempotent. It writes clear errors to the journal and does not
# block the boot.
set -u

KUBECTL=/usr/local/bin/kubectl
TAG=ruddervirt-boot-recover
API_DEADLINE=300   # seconds to wait for the k3s API after boot
CNI_DEADLINE=300   # seconds to wait for kube-ovn core workload convergence
REAPED_TOTAL=0     # corpses swept this boot, accumulated across reap cycles

log() { echo "[$TAG] $*"; }

# The kube-ovn workloads that the network needs, by the "app" pod label of
# each workload. This is the same set as k3s.KubeOvnCoreWorkloads in
# ruddervirt-setup. kube-ovn-pinger is a diagnostic side-car, and the script
# does not wait for it, on purpose.
CNI_WORKLOADS=(
  "daemonset/ovs-ovn ovs"
  "daemonset/kube-ovn-cni kube-ovn-cni"
  "deployment/kube-ovn-controller kube-ovn-controller"
  "deployment/ovn-central ovn-central"
)

wait_for_api() {
  local deadline=$((SECONDS + API_DEADLINE))
  until "$KUBECTL" get --raw=/readyz >/dev/null 2>&1; do
    if ((SECONDS >= deadline)); then
      log "k3s API not ready after ${API_DEADLINE}s - giving up"
      return 1
    fi
    sleep 5
  done
  log "k3s API ready"
}

reap_corpses() {
  # Each pod, in any namespace, with an init container or container that
  # terminated with the reason ContainerStatusUnknown and that is no longer
  # Running. It has no live containers, so a force delete is safe. The
  # controllers create new pods as necessary. The script does not remove
  # Succeeded pods (for example completed helm-install jobs).
  local corpses ns name count
  corpses=$("$KUBECTL" get pods -A --no-headers \
      --field-selector=status.phase!=Running,status.phase!=Succeeded 2>/dev/null \
    | awk '$4 ~ /ContainerStatusUnknown/ {print $1"/"$2}')
  count=0
  while IFS=/ read -r ns name; do
    [ -n "${ns:-}" ] || continue
    [ -n "${name:-}" ] || continue
    if "$KUBECTL" -n "$ns" delete pod "$name" --force --grace-period=0 >/dev/null 2>&1; then
      count=$((count + 1))
      log "reaped corpse $ns/$name"
    fi
  done <<< "$corpses"
  REAPED_TOTAL=$((REAPED_TOTAL + count))
  if (( count > 0 )); then
    log "reaped ${count} shutdown corpse(s) (running total ${REAPED_TOTAL} this run)"
  fi
}

sweep_failed() {
  # Pods that a controller owns and that ended in phase Failed with real
  # termination records (exit codes). They are the siblings of the
  # ContainerStatusUnknown corpses. After a reboot or a k3s restart, kubelet
  # records a clean stop for each pod that it could reconcile before it
  # stopped. The controller replaces the pod, and nothing removes the Failed
  # object, because the terminated-pod GC threshold of kubelet is much too
  # high to start. There is one set of these pods after each reboot. They do
  # no harm, but their number grows.
  #
  # A delete is safe. phase=Failed means that there are no live containers.
  # Each Deployment, DaemonSet, and StatefulSet pod comes back if, and only
  # if, the controller still needs it. A replaced dead pod never comes back.
  # The script leaves out pods that a Job owns (-l '!job-name'). The Job
  # controller counts failed pods against backoffLimit, and a delete can
  # reset that count. Then retries with a limit can loop forever.
  local failed ns name count
  failed=$("$KUBECTL" get pods -A -l '!job-name' --no-headers \
      --field-selector=status.phase=Failed 2>/dev/null)
  count=0
  while read -r ns name _; do
    [ -n "${ns:-}" ] || continue
    [ -n "${name:-}" ] || continue
    if "$KUBECTL" -n "$ns" delete pod "$name" --force --grace-period=0 >/dev/null 2>&1; then
      count=$((count + 1))
      log "removed stale failed pod $ns/$name"
    fi
  done <<< "$failed"
  REAPED_TOTAL=$((REAPED_TOTAL + count))
  if (( count > 0 )); then
    log "removed ${count} stale failed pod(s) (running total ${REAPED_TOTAL} this run)"
  fi
}

sweep_completed() {
  # Pods that a ReplicaSet owns and that kubelet finalized as Succeeded when
  # it adopted pods again after a reboot. Under restartPolicy=Always, a
  # controller pod can never "complete" during usual operation. Thus
  # Succeeded here means that the pod is left over from a restart, and the
  # real pods of the controller replaced it. A delete is safe for the same
  # reasons as in sweep_failed. The script also leaves out pods that a Job
  # owns, because the owner of the finished Job objects manages them, not a
  # pod sweeper.
  local succeeded ns name count
  succeeded=$("$KUBECTL" get pods -A -l '!job-name' --no-headers \
      --field-selector=status.phase=Succeeded 2>/dev/null)
  count=0
  while read -r ns name _; do
    [ -n "${ns:-}" ] || continue
    [ -n "${name:-}" ] || continue
    if "$KUBECTL" -n "$ns" delete pod "$name" --force --grace-period=0 >/dev/null 2>&1; then
      count=$((count + 1))
      log "removed completed pod $ns/$name"
    fi
  done <<< "$succeeded"
  REAPED_TOTAL=$((REAPED_TOTAL + count))
  if (( count > 0 )); then
    log "removed ${count} completed pod(s) (running total ${REAPED_TOTAL} this run)"
  fi
}

sweep_all() {
  reap_corpses
  sweep_failed
  sweep_completed
}

wait_for_cni() {
  # Wait for pods in phase Running, not with `rollout status`. `rollout
  # status` reads the numberAvailable of the DaemonSet, which corpses can
  # block, so it can be wrong after a reboot.
  #
  # Remove corpses in each loop cycle. The reconcile burst after a reboot can
  # make corpses at any time while the cluster becomes ready, not only in the
  # first seconds. An example is a controller that creates pods again while
  # kube-ovn is still starting after a hard reboot. Each cycle removes
  # corpses first, then checks which core workloads are Ready. The cluster
  # counts as ready only after a cycle that needed no more work.
  #
  # Note: under `set -u`, `local name` without `=` declares the variable as
  # unset in the function. The first read of ${done_workloads} below then
  # stops the script with "unbound variable". This bash problem occurred on
  # real hosts with the boot unit. The explicit ="" sets the start value of
  # the set.
  local deadline=$((SECONDS + CNI_DEADLINE)) w kind sel done_workloads="" done_count=0
  while :; do
    sweep_all
    for w in "${CNI_WORKLOADS[@]}"; do
      set -- $w
      kind=$1; sel=$2
      case " $done_workloads " in
        *" $w "*) continue ;;
      esac
      if "$KUBECTL" -n kube-system wait --for=condition=Ready pod -l "app=$sel" \
          --field-selector=status.phase=Running --timeout=1s >/dev/null 2>&1; then
        log "kube-ovn $kind ready"
        done_workloads="$done_workloads $w"
        done_count=$((done_count + 1))
      fi
    done
    # Count entries, not words. Each workload ID "$w" is "kind selector",
    # which is two words. Thus `set -- $done_workloads; (( $# == N ))` is
    # never true (there are 2N words), and the wait always uses all of
    # CNI_DEADLINE, also when all core workloads are Ready.
    if (( done_count == ${#CNI_WORKLOADS[@]} )); then
      return 0
    fi
    if ((SECONDS >= deadline)); then
      log "kube-ovn core workloads not ready after ${CNI_DEADLINE}s - giving up"
      return 1
    fi
    sleep 5
  done
}

main() {
  # --reap-only: one sweep, with no wait for the API or the CNI. The timer
  # unit uses this mode. A k3s or containerd restart (a new run of
  # ruddervirt-setup, a crash restart, or other cause) stops containers
  # outside the boot period. Thus a sweep at a low frequency that runs
  # forever finds what the boot unit cannot find, because the boot unit exits
  # after the CNI is ready. When the API is down, the sweep does nothing and
  # shows no message, because reap_corpses finds nothing.
  if [ "${1:-}" = "--reap-only" ]; then
    log "starting stale-pod sweep (timer)"
    sweep_all
    log "sweep complete (${REAPED_TOTAL:-0} stale pod(s) removed)"
    return 0
  fi
  log "starting post-boot recovery"
  wait_for_api || return 1
  sweep_all
  wait_for_cni || return 1
  log "cluster converged (${REAPED_TOTAL:-0} stale pod(s) removed this boot)"
}

main "$@"
