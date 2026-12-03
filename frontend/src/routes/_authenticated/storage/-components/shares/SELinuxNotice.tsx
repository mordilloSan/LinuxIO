import { useQuery } from "@tanstack/react-query";

import { linuxio } from "@/api";
import AppAlert, { AppAlertTitle } from "@/components/ui/AppAlert";
import AppButton from "@/components/ui/AppButton";
import useAuth from "@/hooks/useAuth";

const NOTICES = {
  samba: {
    title: "SELinux is blocking Samba",
    body: "SELinux lets Samba open only folders labelled for it, so Windows and Mac computers are refused in shared folders and SMB shares on this server. Allowing it turns on the SELinux setting samba_export_all_rw for the whole server: SELinux then no longer limits which files Samba may reach. File permissions and each folder's access still apply.",
    allow: "Allow Samba",
  },
  rsync: {
    title: "SELinux is blocking the rsync service",
    body: "SELinux lets the rsync service open only folders labelled for it, so the NAS is refused the module's folder on this server. Allowing it turns on the SELinux setting rsync_export_all_ro for the whole server: SELinux then no longer limits which files the rsync service may read. The module stays read-only, open only to the NAS address with its password.",
    allow: "Allow rsync",
  },
} as const;

/**
 * Says that SELinux keeps a service out of the folders it shares and, for a
 * session with sudo, offers to turn on the service's SELinux boolean
 * (docs/shared-folders.md, "SELinux"). The notice goes when the status, read
 * again after the change, says the service is no longer blocked; a failure
 * stays in view.
 */
const SELinuxNotice = ({ service }: { service: keyof typeof NOTICES }) => {
  const { privileged } = useAuth();
  const { data } = useQuery(linuxio.shares.get_selinux);
  const {
    error,
    isPending,
    mutate: allow,
  } = linuxio.shares.allow_selinux.useMutation();
  const blocked = service === "samba" ? data?.sambaBlocked : data?.rsyncBlocked;
  if (!blocked && !error) return null;
  const notice = NOTICES[service];

  return (
    <>
      {blocked && (
        <AppAlert
          action={
            privileged && (
              <AppButton
                disabled={isPending}
                onClick={() => allow({ service })}
                size="small"
                variant="outlined"
              >
                {isPending ? "Allowing…" : notice.allow}
              </AppButton>
            )
          }
          role="note"
          severity="warning"
        >
          <AppAlertTitle>{notice.title}</AppAlertTitle>
          {notice.body}
        </AppAlert>
      )}
      {error && (
        <AppAlert severity="error">
          <AppAlertTitle>Unable to change the SELinux setting</AppAlertTitle>
          {error.message}
        </AppAlert>
      )}
    </>
  );
};

export default SELinuxNotice;
