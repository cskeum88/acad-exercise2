// 자전거에 붙은 QR 글에서 자전거 번호를 읽는다. 지금은 QR에 번호가 글 그대로 들어 있다 (예: "B001").
// 실제 제조사 스티커의 형식은 10단계(과제 2)에서 확인한다. 형식이 다르면 이 함수만 바꾼다.
export function bikeIdFromQr(text: string): string | null {
  const id = text.trim();
  return /^[A-Za-z0-9-]{1,20}$/.test(id) ? id : null;
}

// 카메라를 켜지 못했을 때의 문구. name 은 getUserMedia 가 던진 오류의 이름,
// 빈 값은 카메라 기능 자체가 없는 것이다 (https 가 아닌 주소이거나 오래된 브라우저).
export function cameraErrorText(name: string): string {
  switch (name) {
    case "":
      return "이 화면에서는 카메라를 쓸 수 없어요. 주소가 https로 시작하는지 확인하고, 최신 Safari나 Chrome으로 열어 주세요.";
    case "NotAllowedError":
      return "카메라 사용이 막혀 있어요. 브라우저 설정에서 이 사이트의 카메라를 허용한 뒤 다시 찍어 주세요.";
    case "NotFoundError":
      return "카메라를 찾지 못했어요. 카메라가 있는 휴대폰으로 열어 주세요.";
    default:
      return "카메라를 켜지 못했어요. 카메라를 쓰는 다른 앱을 닫고 다시 찍어 주세요.";
  }
}
