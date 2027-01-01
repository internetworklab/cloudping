"use client";

import { Suspense } from "react";
import { useSearchParams } from "next/navigation";
import { AuthCard, AuthLoading } from "@/components/auth/AuthCard";
import { DeviceFlow } from "./DeviceFlow";

function DeviceRequest() {
  const searchParams = useSearchParams();
  const userCode = searchParams.get("user_code");
  // A different code in the URL is a different grant: remount so no state carries over.
  return <DeviceFlow key={userCode ?? ""} initialUserCode={userCode} />;
}

export default function DevicePage() {
  // useSearchParams needs a Suspense boundary for the static export; the fallback is what a
  // visitor sees before the page script has loaded.
  return (
    <Suspense
      fallback={
        <AuthCard title="Enter the code from terminal">
          <AuthLoading label="Loading the device sign-in…" />
        </AuthCard>
      }
    >
      <DeviceRequest />
    </Suspense>
  );
}
