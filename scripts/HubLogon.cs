// Manage only the forwarding account's LSA entries. Export/import of
// system policy would also replace other principals' assignments.
using System;
using System.Collections.Generic;
using System.ComponentModel;
using System.Runtime.InteropServices;
using System.Security.Principal;

public static class HubLogon {
    [StructLayout(LayoutKind.Sequential)]
    struct Attributes {
        public uint Length;
        public IntPtr Root, Name;
        public uint Flags;
        public IntPtr Descriptor, Quality;
    }

    [StructLayout(LayoutKind.Sequential)]
    struct Text {
        public ushort Length, Capacity;
        public IntPtr Buffer;
    }

    const string Dll = "advapi32.dll";
    [DllImport(Dll)] static extern uint LsaOpenPolicy(IntPtr system, ref Attributes attrs, uint access, out IntPtr policy);
    [DllImport(Dll)] static extern uint LsaClose(IntPtr policy);
    [DllImport(Dll)] static extern uint LsaFreeMemory(IntPtr p);
    [DllImport(Dll)] static extern int LsaNtStatusToWinError(uint code);
    [DllImport(Dll)] static extern uint LsaEnumerateAccountRights(IntPtr policy, byte[] sid, out IntPtr rights, out int count);
    [DllImport(Dll)] static extern uint LsaAddAccountRights(IntPtr policy, byte[] sid, ref Text right, int count);
    [DllImport(Dll)] static extern uint LsaRemoveAccountRights(IntPtr policy, byte[] sid, byte all, IntPtr rights, int count);

    static void Check(uint status) {
        if (status != 0) throw new Win32Exception(LsaNtStatusToWinError(status));
    }

    public static bool Rights(SecurityIdentifier account, string action) {
        byte[] sid = new byte[account.BinaryLength];
        account.GetBinaryForm(sid, 0);
        Attributes attrs = new Attributes();
        attrs.Length = (uint)Marshal.SizeOf(attrs);
        IntPtr policy;
        // POLICY_LOOKUP_NAMES and, only when assigning rights, POLICY_CREATE_ACCOUNT.
        Check(LsaOpenPolicy(IntPtr.Zero, ref attrs, action == "add" ? 0x810u : 0x800u, out policy));
        try {
            IntPtr rights;
            int count;
            var existing = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
            uint status = LsaEnumerateAccountRights(policy, sid, out rights, out count);
            if (status != 0xc0000034) { // STATUS_OBJECT_NAME_NOT_FOUND: no assignments.
                Check(status);
                try {
                    for (int i = 0; i < count; ++i) {
                        Text text = (Text)Marshal.PtrToStructure(IntPtr.Add(rights, i * Marshal.SizeOf(typeof(Text))), typeof(Text));
                        existing.Add(Marshal.PtrToStringUni(text.Buffer, text.Length / 2));
                    }
                } finally { LsaFreeMemory(rights); }
            }
            if (action == "remove") {
                if (existing.Count != 0) Check(LsaRemoveAccountRights(policy, sid, 1, IntPtr.Zero, 0));
                return true;
            }
            if (existing.Contains("SeDenyNetworkLogonRight")) return false;
            foreach (string kind in new [] {"Interactive", "RemoteInteractive", "Batch", "Service"}) {
                string name = "SeDeny" + kind + "LogonRight";
                if (existing.Contains(name)) continue;
                if (action != "add") return false;
                Text text = new Text();
                text.Length = (ushort)(2 * name.Length);
                text.Capacity = (ushort)(text.Length + 2);
                text.Buffer = Marshal.StringToHGlobalUni(name);
                try { Check(LsaAddAccountRights(policy, sid, ref text, 1)); }
                finally { Marshal.FreeHGlobal(text.Buffer); }
            }
            return true;
        } finally { LsaClose(policy); }
    }
}
