import { useCallback, useEffect, useState } from "react";
import type { Bike, Client } from "./api/client";

// 자전거 목록. 모두에게 같은 목록이라 3초마다 다시 묻는다. 지도와, 다른 화면의 자전거 이름이 함께 쓴다.
export function useBikes(client: Client) {
  const [bikes, setBikes] = useState<Bike[]>([]);
  const [paused, setPaused] = useState(false); // 연동 장애로 새 예약을 잠시 받지 않음

  const loadBikes = useCallback(async () => {
    const { data } = await client.GET("/api/v1/bikes", { params: { header: {} } });
    if (!data) return;
    setBikes(data.bikes);
    setPaused(data.reservationsPaused);
  }, [client]);

  useEffect(() => {
    void loadBikes();
    const t = setInterval(() => void loadBikes(), 3000);
    return () => clearInterval(t);
  }, [loadBikes]);

  const nameOf = useCallback((id: string) => bikes.find((b) => b.id === id)?.name ?? id, [bikes]);
  return { bikes, paused, loadBikes, nameOf };
}
