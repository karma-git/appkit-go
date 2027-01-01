import { Redirect } from "expo-router";
import { login } from "../host";
export default function Home() {
  return (
    <Redirect
      href={
        login.mode === "telegram"
          ? "/lesson/start?host=telegram"
          : "/lesson/start"
      }
    />
  );
}
